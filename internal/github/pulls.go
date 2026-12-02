package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// GitHub returns at most 3000 files for a pull request.
const maxPullRequestFiles = 3000

// PullRequestDetail is a pull request as the REST API returns it.
type PullRequestDetail struct {
	PullRequest
	Body string `json:"body"`
}

// File is one changed file. Patch is empty for binary files and for diffs
// GitHub considers too large.
type File struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	// "added", "removed", "modified", "renamed", "copied", "changed" or "unchanged".
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Patch     string `json:"patch"`
}

// Comparison is the difference between two commits.
type Comparison struct {
	// "ahead" when head contains base; "diverged" after a force push.
	Status string `json:"status"`
	Files  []File `json:"files"`
}

// ErrTooLarge means a file is too big for the contents API.
var ErrTooLarge = errors.New("github: file too large")

// GetPullRequest returns a pull request with its description.
func (c *Client) GetPullRequest(ctx context.Context, repo string, number int) (*PullRequestDetail, error) {
	var pr PullRequestDetail
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repoPath(repo), number), nil, &pr); err != nil {
		return nil, err
	}

	return &pr, nil
}

// ListPullRequestFiles returns the files a pull request changes.
func (c *Client) ListPullRequestFiles(ctx context.Context, repo string, number int) ([]File, error) {
	var all []File
	next := fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=%d", repoPath(repo), number, perPage)
	for next != "" && len(all) < maxPullRequestFiles {
		var page []File
		var err error
		next, err = c.doPage(ctx, next, &page)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
	}

	return all, nil
}

// CompareCommits returns the files changed between base and head.
func (c *Client) CompareCommits(ctx context.Context, repo, base, head string) (*Comparison, error) {
	var cmp Comparison
	path := fmt.Sprintf("/repos/%s/compare/%s...%s", repoPath(repo), url.PathEscape(base), url.PathEscape(head))
	if err := c.do(ctx, http.MethodGet, path, nil, &cmp); err != nil {
		return nil, err
	}

	return &cmp, nil
}

// GetFileContent returns a file at a commit. Files over 1 MB return
// ErrTooLarge.
func (c *Client) GetFileContent(ctx context.Context, repo, filePath, ref string) ([]byte, error) {
	var resp struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	path := fmt.Sprintf("/repos/%s/contents/%s?ref=%s", repoPath(repo), escapePath(filePath), url.QueryEscape(ref))
	if err := c.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Type != "file" {
		return nil, fmt.Errorf("github: %s is a %s, not a file", filePath, resp.Type)
	}
	// Files between 1 and 100 MB come back with no content.
	if resp.Encoding != "base64" {
		return nil, ErrTooLarge
	}

	return base64.StdEncoding.DecodeString(strings.ReplaceAll(resp.Content, "\n", ""))
}

// repoPath escapes "owner/name" without escaping the slash.
func repoPath(fullName string) string {
	return escapePath(fullName)
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}

	return strings.Join(parts, "/")
}
