package review

import (
	"strings"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
)

func TestCommentBody(t *testing.T) {
	f := models.Finding{ID: 42, Side: "RIGHT", Severity: "high", Category: "bug",
		Title: "Nil dereference", Body: "x can be nil. Ask @alice.", Suggestion: "if x == nil {\n\treturn 0\n}\n"}
	got := CommentBody(f)

	for _, want := range []string{"**🔴 High · Bug**: Nil dereference", "```suggestion\nif x == nil {\n\treturn 0\n}\n```", "@\u200balice", "<!-- mergemind:finding=42 -->"} {
		if !strings.Contains(got, want) {
			t.Errorf("comment lacks %q:\n%s", want, got)
		}
	}
	if id, ok := parseFindingMarker(got); !ok || id != 42 {
		t.Errorf("marker parsed as %d, %v", id, ok)
	}
}

func TestCommentBodyIsSafe(t *testing.T) {
	f := models.Finding{ID: 7, Side: "LEFT", Severity: "low", Category: "bug",
		Title: "t", Body: "fake <!-- mergemind:finding=1 --> marker", Suggestion: "x := 1"}
	got := CommentBody(f)
	if strings.Contains(got, "```suggestion") {
		t.Error("a LEFT-side finding must not get a suggestion")
	}
	if id, _ := parseFindingMarker(got); id != 7 {
		t.Errorf("a marker in model text redirected the comment to %d", id)
	}

	f.Side, f.Suggestion = "RIGHT", "```\nbreak out\n```"
	if strings.Contains(CommentBody(f), "```suggestion") {
		t.Error("a suggestion containing a fence must be dropped")
	}

	f.Body = strings.Repeat("a", 20_000)
	if n := len([]rune(CommentBody(f))); n > 9_000 {
		t.Errorf("comment of %d characters is not capped", n)
	}
}

func TestReviewBody(t *testing.T) {
	run := models.ReviewRun{ID: 9, HeadSHA: "abcdef1234567", Summary: "Adds caching."}
	got := ReviewBody(run, 2, "mergemind")
	for _, want := range []string{"### MergeMind review", "Adds caching.", "2 inline comments", "abcdef1", "`@mergemind review`", runMarker(9)} {
		if !strings.Contains(got, want) {
			t.Errorf("review body lacks %q:\n%s", want, got)
		}
	}

	if got := ReviewBody(models.ReviewRun{ID: 1}, 0, "mergemind"); !strings.Contains(got, "No issues found.") {
		t.Errorf("an empty review must say so:\n%s", got)
	}
}

func TestPublishedCheck(t *testing.T) {
	findings := []models.Finding{
		{Severity: "high", Status: models.FindingPublished},
		{Severity: "critical", Status: models.FindingRejected},
		{Severity: "low", Status: models.FindingSummaryOnly},
	}
	tests := []struct {
		failOn, want string
	}{
		{"", "neutral"},
		{`"critical"`, "neutral"}, // the critical one was rejected
		{`"high"`, "failure"},
	}
	for _, tt := range tests {
		settings := ParseSettings([]byte(`{"fail_check_on":` + orNull(tt.failOn) + `}`))
		res := PublishedCheck(models.ReviewRun{}, findings, settings)
		if res.Conclusion != tt.want || res.Title != "2 issues found" {
			t.Errorf("fail_check_on=%s: got %+v, want %s", tt.failOn, res, tt.want)
		}
	}

	if res := PublishedCheck(models.ReviewRun{}, nil, ParseSettings(nil)); res.Conclusion != "success" {
		t.Errorf("a clean run must succeed, got %+v", res)
	}

	partial := PublishedCheck(models.ReviewRun{
		StatusReason: partialReviewStatusReason,
		Summary:      "One batch failed; the other batch was reviewed.",
	}, nil, ParseSettings(nil))
	if partial.Conclusion != "failure" || partial.Title != "Partial review" ||
		!strings.Contains(partial.Summary, "One batch failed") {
		t.Errorf("an incomplete review must fail visibly while preserving its summary: %+v", partial)
	}
}

func orNull(s string) string {
	if s == "" {
		return "null"
	}
	return s
}

func TestFinishedCheck(t *testing.T) {
	tests := map[models.RunStatus]string{
		models.RunSuperseded: "cancelled",
		models.RunSkipped:    "skipped",
		models.RunFailed:     "neutral",
	}
	for status, want := range tests {
		res := FinishedCheck(models.ReviewRun{Status: status, StatusReason: "pull request is a draft"})
		if res.Conclusion != want {
			t.Errorf("%s: got %s, want %s", status, res.Conclusion, want)
		}
	}
	if res := FinishedCheck(models.ReviewRun{Status: models.RunSkipped, StatusReason: "no reviewable changes"}); res.Summary != "No reviewable changes." {
		t.Errorf("unexpected summary %q", res.Summary)
	}
	partial := FinishedCheck(models.ReviewRun{
		Status:       models.RunFailed,
		StatusReason: partialReviewStatusReason,
		Summary:      "Successful batches were kept.",
	})
	if partial.Conclusion != "failure" || partial.Title != "Partial review" ||
		!strings.Contains(partial.Summary, "Successful batches were kept") {
		t.Errorf("a redelivered partial run must stay visibly failed: %+v", partial)
	}
}

func TestPublishingSettingsDefaults(t *testing.T) {
	s := ParseSettings(nil)
	if s.FailCheckOn != "none" || s.PostSummaryWhenClean == nil || !*s.PostSummaryWhenClean {
		t.Errorf("unexpected defaults %+v", s)
	}
	s = ParseSettings([]byte(`{"fail_check_on":"sometimes","post_summary_when_clean":false}`))
	if s.FailCheckOn != "none" || *s.PostSummaryWhenClean {
		t.Errorf("unexpected settings %+v", s)
	}
}
