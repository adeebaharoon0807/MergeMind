package models

import (
	"sync"
	"testing"

	"gorm.io/gorm/schema"
)

// GORM splits acronyms in surprising ways, so pin the columns that need a tag.
// Integration tests check every model against the real schema.
func TestAcronymColumns(t *testing.T) {
	tests := []struct {
		model         any
		field, column string
	}{
		{&Repository{}, "GitHubID", "github_id"},
		{&Installation{}, "GitHubID", "github_id"},
		{&PullRequest{}, "GitHubUpdatedAt", "github_updated_at"},
		{&ReviewRun{}, "CostMicroUSD", "cost_micro_usd"},
		{&ReviewRun{}, "GitHubReviewID", "github_review_id"},
		{&ReviewRun{}, "ReservedMicroUSD", "reserved_micro_usd"},
		{&Finding{}, "GitHubCommentID", "github_comment_id"},
		{&LLMCall{}, "LatencyMS", "latency_ms"},
		{&User{}, "GitHubID", "github_id"},
		{&User{}, "AvatarURL", "avatar_url"},
	}
	for _, tt := range tests {
		s, err := schema.Parse(tt.model, &sync.Map{}, schema.NamingStrategy{})
		if err != nil {
			t.Fatal(err)
		}
		if got := s.LookUpField(tt.field).DBName; got != tt.column {
			t.Errorf("%s.%s maps to %q, want %q", s.Name, tt.field, got, tt.column)
		}
	}
}

func TestRunTransitions(t *testing.T) {
	all := []RunStatus{RunQueued, RunRunning, RunPublishing, RunCompleted, RunFailed, RunSkipped, RunSuperseded}
	for _, from := range all {
		for _, to := range all {
			allowed := from.CanTransitionTo(to)
			if !from.IsActive() && allowed {
				t.Errorf("finished status %s must not move to %s", from, to)
			}
			if from == to && allowed {
				t.Errorf("%s must not move to itself", from)
			}
		}
		if from.IsActive() && !from.CanTransitionTo(RunSuperseded) {
			t.Errorf("%s must be supersedable", from)
		}
	}
	if RunQueued.CanTransitionTo(RunCompleted) {
		t.Error("a queued run must not complete directly")
	}
}
