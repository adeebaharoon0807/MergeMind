package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// CommentKind says which API a comment belongs to: conversation comments on
// a pull request are issue comments; inline comments are review comments.
type CommentKind string

const (
	OnIssueComment  CommentKind = "issues"
	OnReviewComment CommentKind = "pulls"
)

// GetPermission returns a user's permission on a repository: "admin",
// "write", "read" or "none". Maintainers report "write".
func (c *Client) GetPermission(ctx context.Context, repo, user string) (string, error) {
	var resp struct {
		Permission string `json:"permission"`
	}
	path := fmt.Sprintf("/repos/%s/collaborators/%s/permission", repoPath(repo), url.PathEscape(user))
	err := c.do(ctx, http.MethodGet, path, nil, &resp)
	if errors.Is(err, ErrNotFound) {
		return "none", nil
	}
	if err != nil {
		return "", err
	}

	return resp.Permission, nil
}

// CanWrite reports whether a permission allows changing the repository.
func CanWrite(permission string) bool {
	return permission == "admin" || permission == "write"
}

// AddReaction reacts to a comment, for example with "eyes" or "+1". Reacting
// twice is harmless.
func (c *Client) AddReaction(ctx context.Context, repo string, kind CommentKind, commentID int64, content string) error {
	path := fmt.Sprintf("/repos/%s/%s/comments/%d/reactions", repoPath(repo), kind, commentID)
	return c.do(ctx, http.MethodPost, path, map[string]string{"content": content}, nil)
}
