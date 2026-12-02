package github

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// ReviewComment is one inline comment in a review request. Line is the last
// line of the range; StartLine is set only for multi-line comments.
type ReviewComment struct {
	Path      string `json:"path"`
	Body      string `json:"body"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
}

// ReviewRequest creates a pull request review. Event "COMMENT" neither
// approves nor blocks the pull request.
type ReviewRequest struct {
	CommitID string          `json:"commit_id"`
	Body     string          `json:"body"`
	Event    string          `json:"event"`
	Comments []ReviewComment `json:"comments,omitempty"`
}

type Review struct {
	ID          int64     `json:"id"`
	Body        string    `json:"body"`
	User        User      `json:"user"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// PostedComment is an inline comment as GitHub stores it.
type PostedComment struct {
	ID          int64  `json:"id"`
	Body        string `json:"body"`
	Path        string `json:"path"`
	InReplyToID int64  `json:"in_reply_to_id"`
}

func (c *Client) CreateReview(ctx context.Context, repo string, number int, req ReviewRequest) (*Review, error) {
	var review Review
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews", repoPath(repo), number)
	if err := c.do(ctx, http.MethodPost, path, req, &review); err != nil {
		return nil, err
	}

	return &review, nil
}

func (c *Client) ListReviews(ctx context.Context, repo string, number int) ([]Review, error) {
	var all []Review
	next := fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=%d", repoPath(repo), number, perPage)
	for next != "" {
		var page []Review
		var err error
		if next, err = c.doPage(ctx, next, &page); err != nil {
			return nil, err
		}
		all = append(all, page...)
	}

	return all, nil
}

func (c *Client) ListReviewComments(ctx context.Context, repo string, number int, reviewID int64) ([]PostedComment, error) {
	var all []PostedComment
	next := fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/comments?per_page=%d", repoPath(repo), number, reviewID, perPage)
	for next != "" {
		var page []PostedComment
		var err error
		if next, err = c.doPage(ctx, next, &page); err != nil {
			return nil, err
		}
		all = append(all, page...)
	}

	return all, nil
}
