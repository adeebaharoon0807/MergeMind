package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OAuthToken is a user-to-server token for the App, acting as the user.
type OAuthToken struct {
	AccessToken string
	// ExpiresAt is zero when the App does not use expiring user tokens.
	ExpiresAt time.Time
}

// ErrBadVerificationCode means the authorization code was wrong, expired or
// already used.
var ErrBadVerificationCode = errors.New("github: bad or expired authorization code")

// ExchangeCode trades the code GitHub sent to the OAuth callback for a user
// token.
func ExchangeCode(ctx context.Context, httpClient *http.Client, webURL, clientID, clientSecret, code, redirectURI string) (*OAuthToken, error) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}
	form := url.Values{
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(webURL, "/")+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return nil, responseError(resp)
	}

	// Errors come back with status 200 and an "error" field.
	var body struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxErrorBody)).Decode(&body); err != nil {
		return nil, fmt.Errorf("github: decode token response: %w", err)
	}
	switch {
	case body.Error == "bad_verification_code":
		return nil, ErrBadVerificationCode
	case body.Error != "":
		// Never include the response: it may echo the request.
		return nil, fmt.Errorf("github: token exchange failed: %s", body.Error)
	case body.AccessToken == "":
		return nil, errors.New("github: token exchange returned no token")
	}

	token := &OAuthToken{AccessToken: body.AccessToken}
	if body.ExpiresIn > 0 {
		token.ExpiresAt = time.Now().Add(time.Duration(body.ExpiresIn) * time.Second)
	}

	return token, nil
}

// NewUserClient returns a client that acts as a user with their OAuth token.
func NewUserClient(token, baseURL string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), http: httpClient, auth: func(context.Context) (string, error) {
		return "Bearer " + token, nil
	}}
}

// AuthUser is the logged-in user.
type AuthUser struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

// RepoPermissions is what a user may do in a repository.
type RepoPermissions struct {
	Admin    bool `json:"admin"`
	Maintain bool `json:"maintain"`
	Push     bool `json:"push"`
	Triage   bool `json:"triage"`
	Pull     bool `json:"pull"`
}

// UserRepository is a repository with the user's permissions in it.
type UserRepository struct {
	Repository
	Permissions RepoPermissions `json:"permissions"`
}

func (c *Client) GetUser(ctx context.Context) (*AuthUser, error) {
	var u AuthUser
	if err := c.do(ctx, http.MethodGet, "/user", nil, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// ListUserInstallations returns the App's installations the user can access.
func (c *Client) ListUserInstallations(ctx context.Context) ([]Installation, error) {
	var all []Installation
	next := fmt.Sprintf("/user/installations?per_page=%d", perPage)
	for next != "" {
		var page struct {
			Installations []Installation `json:"installations"`
		}
		var err error
		if next, err = c.doPage(ctx, next, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Installations...)
	}
	return all, nil
}

// ListUserInstallationRepos returns the repositories of an installation the
// user can access, with their permissions.
func (c *Client) ListUserInstallationRepos(ctx context.Context, installationID int64) ([]UserRepository, error) {
	var all []UserRepository
	next := fmt.Sprintf("/user/installations/%d/repositories?per_page=%d", installationID, perPage)
	for next != "" {
		var page struct {
			Repositories []UserRepository `json:"repositories"`
		}
		var err error
		if next, err = c.doPage(ctx, next, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Repositories...)
	}
	return all, nil
}
