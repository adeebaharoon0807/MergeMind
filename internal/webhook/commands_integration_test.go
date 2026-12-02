//go:build integration

package webhook

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
)

// editFixture loads a fixture and applies changes to its decoded JSON.
func editFixture(t *testing.T, name string, edit func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	must(t, json.Unmarshal(fixture(t, name), &m))
	if edit != nil {
		edit(m)
	}
	raw, err := json.Marshal(m)
	must(t, err)
	return raw
}

func asSender(login, kind string) func(m map[string]any) {
	return func(m map[string]any) {
		m["sender"] = map[string]any{"login": login, "type": kind}
	}
}

// reviewed sets up a pull request with one finished run.
func reviewed(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.install(t)
	e.deliver(t, "pull_request", fixture(t, "pull_request_opened.json"))
	return e
}

func TestReviewCommandStartsFullReview(t *testing.T) {
	e := reviewed(t)

	d := e.deliver(t, "issue_comment", fixture(t, "issue_comment_created.json"))
	if d.Status != models.DeliveryProcessed {
		t.Fatalf("unexpected delivery %s %q", d.Status, d.Error)
	}
	runs := e.runs(t)
	if len(runs) != 2 || runs[0].Status != models.RunSuperseded || runs[1].Trigger != models.TriggerComment || runs[1].Status != models.RunQueued {
		t.Errorf("unexpected runs %+v", runs)
	}
	// The superseded run's check gets closed.
	publish := e.tasks(t, queue.TaskPublishReview)
	if len(publish) != 1 {
		t.Fatalf("want one publish task for the superseded run, got %d", len(publish))
	}
	var payload queue.RunReviewPayload
	must(t, json.Unmarshal(publish[0].Payload, &payload))
	if payload.RunID != runs[0].ID {
		t.Errorf("publish task is for run %d, want %d", payload.RunID, runs[0].ID)
	}
	if r := e.gh.reacted(); len(r) != 1 || r[0] != "issues/3001:eyes" {
		t.Errorf("unexpected reactions %v", r)
	}
}

func TestReviewCommandWorksAfterReview(t *testing.T) {
	e := reviewed(t)
	// The commit was already reviewed; a request reviews it anyway.
	must(t, e.db.Model(&models.PullRequest{}).Where("number = ?", 7).Update("last_reviewed_sha", shaA).Error)

	e.deliver(t, "issue_comment", fixture(t, "issue_comment_created.json"))
	if runs := e.runs(t); len(runs) != 2 {
		t.Errorf("a requested review must run even on a reviewed commit, got %d runs", len(runs))
	}
}

func TestCommandsAreIgnoredWhenNotAllowed(t *testing.T) {
	tests := map[string]struct {
		edit   func(m map[string]any)
		reason string
	}{
		"reader": {asSender("reader-octo", "User"), "commenter cannot run commands"},
		"bot":    {asSender("ci[bot]", "Bot"), "comment is from a bot"},
		"no command": {func(m map[string]any) {
			m["comment"].(map[string]any)["body"] = "mergemind review please"
		}, "no command"},
		"issue, not PR": {func(m map[string]any) {
			delete(m["issue"].(map[string]any), "pull_request")
		}, "comment is not on a pull request"},
		"edited": {func(m map[string]any) { m["action"] = "edited" }, "action not handled"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			e := reviewed(t)
			d := e.deliver(t, "issue_comment", editFixture(t, "issue_comment_created.json", tt.edit))
			if d.Status != models.DeliveryIgnored || d.Error != tt.reason {
				t.Errorf("got %s %q, want ignored %q", d.Status, d.Error, tt.reason)
			}
			if runs := e.runs(t); len(runs) != 1 {
				t.Errorf("no run may start, got %d", len(runs))
			}
			if r := e.gh.reacted(); len(r) != 0 {
				t.Errorf("no reaction expected, got %v", r)
			}
		})
	}
}

// publishedFinding gives the pull request's run a finding posted as GitHub
// comment 88001.
func publishedFinding(t *testing.T, e *env) models.Finding {
	t.Helper()
	run := e.runs(t)[0]
	must(t, e.store.ReplaceFindings(t.Context(), run.ID, []models.Finding{{
		Path: "main.go", StartLine: 3, EndLine: 3, Category: "bug", Severity: "high", Confidence: 0.9,
		Title: "t", Body: "b", Fingerprint: "fp", Status: models.FindingCandidate,
	}}))
	findings, err := e.store.Findings(t.Context(), run.ID)
	must(t, err)
	must(t, e.store.MarkFindingsPublished(t.Context(), run.ID, map[int64]int64{findings[0].ID: 88001}))
	return findings[0]
}

func TestIgnoreCommandResolvesFinding(t *testing.T) {
	e := reviewed(t)
	f := publishedFinding(t, e)

	d := e.deliver(t, "pull_request_review_comment", fixture(t, "review_comment_reply.json"))
	if d.Status != models.DeliveryProcessed {
		t.Fatalf("unexpected delivery %s %q", d.Status, d.Error)
	}
	findings, err := e.store.Findings(t.Context(), f.RunID)
	must(t, err)
	if findings[0].Status != models.FindingResolved {
		t.Errorf("finding status %s, want resolved", findings[0].Status)
	}
	var pr models.PullRequest
	must(t, e.db.First(&pr).Error)
	known, err := e.store.KnownFingerprints(t.Context(), pr.ID)
	must(t, err)
	if !known["fp"] {
		t.Error("a dismissed finding must not be raised again")
	}
	if r := e.gh.reacted(); len(r) != 1 || r[0] != "pulls/4001:+1" {
		t.Errorf("unexpected reactions %v", r)
	}
}

func TestIgnoreCommandNeedsOurComment(t *testing.T) {
	e := reviewed(t)
	publishedFinding(t, e)

	d := e.deliver(t, "pull_request_review_comment", editFixture(t, "review_comment_reply.json", func(m map[string]any) {
		m["comment"].(map[string]any)["in_reply_to_id"] = 12345
	}))
	if d.Status != models.DeliveryIgnored || d.Error != "not a reply to a MergeMind comment" {
		t.Errorf("got %s %q", d.Status, d.Error)
	}

	d = e.deliver(t, "pull_request_review_comment", editFixture(t, "review_comment_reply.json", asSender("reader-octo", "User")))
	if d.Status != models.DeliveryIgnored || d.Error != "commenter cannot run commands" {
		t.Errorf("a reader must not dismiss findings: %s %q", d.Status, d.Error)
	}
}

func TestClosingQueuesCheckClosure(t *testing.T) {
	e := reviewed(t)
	e.deliver(t, "pull_request", prEvent(t, "closed", shaA, t0.Add(time.Minute), func(pr map[string]any) { pr["state"] = "closed" }))

	if n := len(e.tasks(t, queue.TaskPublishReview)); n != 1 {
		t.Errorf("closing must queue the task that closes the run's check, got %d", n)
	}
}
