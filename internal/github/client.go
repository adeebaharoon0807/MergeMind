package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	apiVersion = "2022-11-28"
	userAgent  = "MergeMind"
	perPage    = 100
	// Error bodies are only read to build a short message.
	maxErrorBody = 4 << 10
	// Large enough for 100 repositories or files per page.
	maxResponseBody = 32 << 20
)

var (
	// ErrNotFound means the resource does not exist or the App cannot see it.
	ErrNotFound = errors.New("github: not found")
	// ErrUnauthorized means GitHub rejected the credentials.
	ErrUnauthorized = errors.New("github: unauthorized")
	// ErrAppAuthorizationRequired means the user token is not authorized to
	// access this GitHub App's installations.
	ErrAppAuthorizationRequired = errors.New("github: user token is not authorized for this app")
	// ErrUnprocessable means GitHub understood the request but refused its
	// content, such as a review comment on a line outside the diff.
	ErrUnprocessable = errors.New("github: unprocessable")
)

// RateLimitError means GitHub asked us to wait before trying again.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("github: rate limited, retry after %s", e.RetryAfter)
}

// APIError is any other unsuccessful response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github: %d %s", e.Status, e.Message)
}

// Temporary reports whether retrying may succeed.
func (e *APIError) Temporary() bool {
	return e.Status >= 500
}

// Client makes authenticated requests. Create one with App.Installation.
type Client struct {
	baseURL string
	http    *http.Client
	auth    func(context.Context) (string, error)
}

// ListInstallationRepos returns every repository the installation can access.
func (c *Client) ListInstallationRepos(ctx context.Context) ([]Repository, error) {
	var all []Repository
	next := fmt.Sprintf("/installation/repositories?per_page=%d", perPage)
	for next != "" {
		var page struct {
			Repositories []Repository `json:"repositories"`
		}
		var err error
		next, err = c.doPage(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Repositories...)
	}

	return all, nil
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	_, err := c.request(ctx, method, path, body, out)
	return err
}

// doPage fetches one page and returns the path of the next, or "".
func (c *Client) doPage(ctx context.Context, path string, out any) (string, error) {
	header, err := c.request(ctx, http.MethodGet, path, nil, out)
	if err != nil {
		return "", err
	}

	return nextPage(header.Get("Link"), c.baseURL)
}

func (c *Client) request(ctx context.Context, method, path string, body, out any) (http.Header, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	auth, err := c.auth(ctx)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// The URL holds no secrets; credentials are only in headers.
		return nil, fmt.Errorf("github: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 {
		return nil, responseError(resp)
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody)).Decode(out); err != nil {
			return nil, fmt.Errorf("github: decode %s %s: %w", method, path, err)
		}
	}

	return resp.Header, nil
}

func responseError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &body)

	if wait, limited := rateLimitWait(resp, body.Message, time.Now()); limited {
		return &RateLimitError{RetryAfter: wait}
	}
	if resp.StatusCode == http.StatusForbidden &&
		strings.Contains(strings.ToLower(body.Message), "access token authorized to a github app") {
		return ErrAppAuthorizationRequired
	}

	switch resp.StatusCode {
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %s", ErrUnprocessable, body.Message)
	}

	return &APIError{Status: resp.StatusCode, Message: body.Message}
}

// rateLimitWait follows GitHub's guidance: Retry-After first, then the reset
// time of an exhausted primary limit, then a minute for a secondary limit.
func rateLimitWait(resp *http.Response, message string, now time.Time) (time.Duration, bool) {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}

	if s := resp.Header.Get("Retry-After"); s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs >= 0 {
			return time.Duration(secs) * time.Second, true
		}
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return max(time.Until(time.Unix(reset, 0))+time.Second, time.Second), true
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests || strings.Contains(strings.ToLower(message), "rate limit") {
		return time.Minute, true
	}

	return 0, false
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// nextPage returns the path and query of the next page from a Link header. It
// refuses links to another host, so a token is never sent elsewhere.
func nextPage(link, baseURL string) (string, error) {
	m := nextLink.FindStringSubmatch(link)
	if m == nil {
		return "", nil
	}

	next, err := url.Parse(m[1])
	if err != nil {
		return "", fmt.Errorf("github: bad next link: %w", err)
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	if next.Host != base.Host {
		return "", fmt.Errorf("github: next link points to another host %q", next.Host)
	}

	return strings.TrimPrefix(next.RequestURI(), strings.TrimRight(base.Path, "/")), nil
}
