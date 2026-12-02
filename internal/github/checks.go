package github

import (
	"context"
	"fmt"
	"net/http"
)

// CheckOutput is what a check shows on the commit and in the Checks tab.
// GitHub limits Summary to 65535 characters.
type CheckOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// CheckRun creates or updates a check. Status is "queued", "in_progress" or
// "completed"; Conclusion is set only when completed, to one of "success",
// "neutral", "failure", "cancelled", "skipped", "timed_out" or
// "action_required".
type CheckRun struct {
	Name       string       `json:"name,omitempty"`
	HeadSHA    string       `json:"head_sha,omitempty"`
	Status     string       `json:"status,omitempty"`
	Conclusion string       `json:"conclusion,omitempty"`
	Output     *CheckOutput `json:"output,omitempty"`
}

func (c *Client) CreateCheckRun(ctx context.Context, repo string, run CheckRun) (int64, error) {
	var resp struct {
		ID int64 `json:"id"`
	}
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/check-runs", repoPath(repo)), run, &resp); err != nil {
		return 0, err
	}

	return resp.ID, nil
}

func (c *Client) UpdateCheckRun(ctx context.Context, repo string, id int64, run CheckRun) error {
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/repos/%s/check-runs/%d", repoPath(repo), id), run, nil)
}
