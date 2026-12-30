//go:build integration

package review

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
)

func (e *runEnv) publish(t *testing.T) {
	t.Helper()
	raw, _ := json.Marshal(queue.RunReviewPayload{RunID: e.run.ID})
	mustDo(t, NewPublisher(e.store, e.app, testutil.Logger(), "mergemind").Handle(t.Context(), raw))
}

func (e *runEnv) findings(t *testing.T) []models.Finding {
	t.Helper()
	findings, err := e.store.Findings(t.Context(), e.run.ID)
	mustDo(t, err)
	return findings
}

func (e *runEnv) lastReviewed(t *testing.T) string {
	t.Helper()
	var pr models.PullRequest
	mustDo(t, e.db.First(&pr, e.pr.ID).Error)
	if pr.LastReviewedSHA == nil {
		return ""
	}
	return *pr.LastReviewedSHA
}

func TestPublishPostsReviewAndCompletes(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.handle(t))

	gh := e.gh.snapshot()
	if len(gh.checksMade) != 1 || gh.checksMade[0].Status != "in_progress" || gh.checksMade[0].HeadSHA != headSHA {
		t.Fatalf("the runner did not start a check: %+v", gh.checksMade)
	}
	if run := e.reload(t); run.CheckRunID == nil || *run.CheckRunID != 500 {
		t.Fatalf("check run not saved: %+v", run)
	}

	e.publish(t)
	gh = e.gh.snapshot()
	if len(gh.posts) != 1 {
		t.Fatalf("want one review posted, got %d", len(gh.posts))
	}
	post := gh.posts[0]
	if post.CommitID != headSHA || post.Event != "COMMENT" || !strings.Contains(post.Body, runMarker(e.run.ID)) ||
		!strings.Contains(post.Body, "Adds f.") || len(post.Comments) != 1 {
		t.Errorf("unexpected review %+v", post)
	}
	c := post.Comments[0]
	if c.Path != "main.go" || c.Line != 3 || c.Side != "RIGHT" || c.StartLine != 0 || !strings.Contains(c.Body, "nil dereference") {
		t.Errorf("unexpected comment %+v", c)
	}

	findings := e.findings(t)
	if findings[0].Status != models.FindingPublished || findings[0].GitHubCommentID == nil || *findings[0].GitHubCommentID != 90000 {
		t.Errorf("finding not marked published: %+v", findings[0])
	}
	if len(gh.checkUpdates) != 1 || gh.checkUpdates[0].Conclusion != "neutral" || gh.checkUpdates[0].Output.Title != "1 issue found" {
		t.Errorf("unexpected check update %+v", gh.checkUpdates)
	}
	run := e.reload(t)
	if run.Status != models.RunCompleted || run.GitHubReviewID == nil || *run.GitHubReviewID != 900 {
		t.Errorf("unexpected run %+v", run)
	}
	if got := e.lastReviewed(t); got != headSHA {
		t.Errorf("last reviewed commit is %q, want %q", got, headSHA)
	}

	// A repeated task posts nothing more.
	e.publish(t)
	if n := len(e.gh.snapshot().posts); n != 1 {
		t.Errorf("a repeated task posted again: %d reviews", n)
	}
}

func TestPublishAdoptsReviewFromEarlierAttempt(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.handle(t))
	e.publish(t)

	// Simulate a crash right after posting: nothing was recorded.
	mustDo(t, e.db.Model(&models.ReviewRun{}).Where("id = ?", e.run.ID).
		Updates(map[string]any{"status": models.RunPublishing, "github_review_id": nil}).Error)
	mustDo(t, e.db.Model(&models.Finding{}).Where("run_id = ? AND status = ?", e.run.ID, models.FindingPublished).
		Updates(map[string]any{"status": models.FindingCandidate, "github_comment_id": nil}).Error)

	e.publish(t)
	if n := len(e.gh.snapshot().posts); n != 1 {
		t.Fatalf("the retry posted a second review: %d", n)
	}
	run := e.reload(t)
	if run.Status != models.RunCompleted || run.GitHubReviewID == nil || *run.GitHubReviewID != 900 {
		t.Errorf("the earlier review was not adopted: %+v", run)
	}
	if f := e.findings(t)[0]; f.Status != models.FindingPublished || *f.GitHubCommentID != 90000 {
		t.Errorf("comments were not linked again: %+v", f)
	}
}

func TestPublishFallsBackWhenGitHubRefusesComments(t *testing.T) {
	e := newRunEnv(t)
	e.gh.set(func(f *fakeRepo) { f.reject422 = true })
	mustDo(t, e.handle(t))
	e.publish(t)

	gh := e.gh.snapshot()
	if len(gh.posts) != 2 || len(gh.posts[1].Comments) != 0 || !strings.Contains(gh.posts[1].Body, "**Findings**") ||
		!strings.Contains(gh.posts[1].Body, "nil dereference") {
		t.Fatalf("unexpected posts %+v", gh.posts)
	}
	if f := e.findings(t)[0]; f.Status != models.FindingSummaryOnly {
		t.Errorf("an unposted finding must move to the summary: %+v", f)
	}
	if s := e.reload(t).Status; s != models.RunCompleted {
		t.Errorf("got %s, want completed", s)
	}
}

func TestPublishKeepsPartialRunFailedAndDoesNotAdvanceBaseline(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.db.Model(&models.PullRequest{}).Where("id = ?", e.pr.ID).
		Update("last_reviewed_sha", oldSHA).Error)
	mustDo(t, e.handle(t))
	mustDo(t, e.db.Model(&models.ReviewRun{}).Where("id = ?", e.run.ID).
		Updates(map[string]any{
			"status_reason": partialReviewStatusReason,
			"summary":       "Successful batches were kept. One batch could not be reviewed.",
		}).Error)

	e.publish(t)

	run := e.reload(t)
	if run.Status != models.RunFailed || run.StatusReason != partialReviewStatusReason ||
		!strings.Contains(run.Summary, "Successful batches were kept") {
		t.Errorf("partial review did not retain its failure state and summary: %+v", run)
	}
	if got := e.lastReviewed(t); got != oldSHA {
		t.Errorf("partial review advanced the last-reviewed baseline to %q", got)
	}
	checks := e.gh.snapshot().checkUpdates
	if len(checks) != 1 || checks[0].Conclusion != "failure" || checks[0].Output.Title != "Partial review" {
		t.Errorf("partial review did not publish a failure check: %+v", checks)
	}
}

func TestCleanIncrementalReviewPostsNothing(t *testing.T) {
	e := newRunEnv(t)
	e.llm.review = func(string) (string, error) { return `{"summary":"Looks fine.","findings":[]}`, nil }
	mustDo(t, e.db.Model(&models.PullRequest{}).Where("id = ?", e.pr.ID).Update("last_reviewed_sha", oldSHA).Error)

	mustDo(t, e.handle(t))
	e.publish(t)

	gh := e.gh.snapshot()
	if len(gh.posts) != 0 {
		t.Errorf("a clean incremental review must not post, got %+v", gh.posts)
	}
	if len(gh.checkUpdates) != 1 || gh.checkUpdates[0].Conclusion != "success" {
		t.Errorf("unexpected check %+v", gh.checkUpdates)
	}
	if got := e.lastReviewed(t); got != headSHA {
		t.Errorf("last reviewed commit is %q, want %q", got, headSHA)
	}
}

func TestCleanFullReviewPostsSummary(t *testing.T) {
	e := newRunEnv(t)
	e.llm.review = func(string) (string, error) { return `{"summary":"Looks fine.","findings":[]}`, nil }
	mustDo(t, e.handle(t))
	e.publish(t)

	gh := e.gh.snapshot()
	if len(gh.posts) != 1 || !strings.Contains(gh.posts[0].Body, "Looks fine.") || len(gh.posts[0].Comments) != 0 {
		t.Errorf("unexpected posts %+v", gh.posts)
	}
	if gh.checkUpdates[0].Conclusion != "success" {
		t.Errorf("unexpected check %+v", gh.checkUpdates)
	}
}

func TestEndedRunsCloseTheirCheck(t *testing.T) {
	e := newRunEnv(t)
	e.gh.set(func(f *fakeRepo) { f.head = "head2" }) // the runner skips the run
	mustDo(t, e.handle(t))
	if n := e.count(t, &models.OutboxMessage{}, "task_type = ?", string(queue.TaskPublishReview)); n != 1 {
		t.Fatalf("a skipped run must queue the task that closes its check, got %d", n)
	}
	e.publish(t)

	gh := e.gh.snapshot()
	if len(gh.posts) != 0 || len(gh.checkUpdates) != 1 || gh.checkUpdates[0].Conclusion != "skipped" ||
		gh.checkUpdates[0].Output.Summary != "Pull request has newer commits." {
		t.Errorf("unexpected GitHub calls: posts %+v, checks %+v", gh.posts, gh.checkUpdates)
	}
}

func TestSupersededRunClosesCheckAsCancelled(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.handle(t))
	_, err := e.store.SupersedeActiveRuns(t.Context(), e.pr.ID, "pull request closed")
	mustDo(t, err)
	e.publish(t)

	gh := e.gh.snapshot()
	if len(gh.posts) != 0 || len(gh.checkUpdates) != 1 || gh.checkUpdates[0].Conclusion != "cancelled" {
		t.Errorf("unexpected GitHub calls: posts %+v, checks %+v", gh.posts, gh.checkUpdates)
	}
}

func TestFailCheckOnSeverity(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.db.Model(&models.Repository{}).Where("full_name = ?", "acme/widgets").
		Update("settings", `{"fail_check_on":"high"}`).Error)
	mustDo(t, e.handle(t))
	e.publish(t)

	if c := e.gh.snapshot().checkUpdates; len(c) != 1 || c[0].Conclusion != "failure" {
		t.Errorf("a high finding must fail the check, got %+v", c)
	}
}
