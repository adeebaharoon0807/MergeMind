package review

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/adeebaharoon0807/MergeMind/internal/diff"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
)

// CheckName is the name of the check MergeMind shows on commits.
const CheckName = "MergeMind"

const (
	// GitHub rejects bodies over 65536 characters; leave room for markup.
	maxCommentChars = 8_000
	maxReviewChars  = 60_000
	maxCheckChars   = 60_000
)

var severityLabel = map[string]string{
	"critical": "🛑 Critical",
	"high":     "🔴 High",
	"medium":   "🟠 Medium",
	"low":      "🟡 Low",
}

var categoryLabel = map[string]string{
	"bug":             "Bug",
	"security":        "Security",
	"performance":     "Performance",
	"maintainability": "Maintainability",
}

// Hidden markers tie GitHub objects back to our records. They are what make
// publishing safe to retry.
func runMarker(runID int64) string {
	return fmt.Sprintf("<!-- mergemind:run=%d -->", runID)
}

func findingMarker(findingID int64) string {
	return fmt.Sprintf("<!-- mergemind:finding=%d -->", findingID)
}

var findingMarkerRe = regexp.MustCompile(`<!-- mergemind:finding=(\d+) -->`)

// parseFindingMarker reads the marker MergeMind puts at the end of a
// comment. Only the last one counts, so text quoted earlier in the body
// cannot redirect it.
func parseFindingMarker(body string) (int64, bool) {
	m := findingMarkerRe.FindAllStringSubmatch(body, -1)
	if len(m) == 0 {
		return 0, false
	}
	id, err := strconv.ParseInt(m[len(m)-1][1], 10, 64)
	return id, err == nil
}

var mention = regexp.MustCompile(`@([A-Za-z0-9])`)

// sanitize makes model output safe to post. It stops @mentions from
// notifying anyone, removes HTML comments that could imitate our markers,
// and caps the length.
func sanitize(text string, maxChars int) string {
	text = strings.ReplaceAll(text, "<!--", "&lt;!--")
	text = mention.ReplaceAllString(text, "@​$1")
	return truncate(text, maxChars)
}

func truncate(text string, maxChars int) string {
	if utf8.RuneCountInString(text) <= maxChars {
		return text
	}
	runes := []rune(text)
	return string(runes[:maxChars-1]) + "…"
}

// CommentBody renders one inline comment.
func CommentBody(f models.Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**%s · %s**: %s\n\n%s", severityLabel[f.Severity], categoryLabel[f.Category],
		sanitize(f.Title, 300), sanitize(f.Body, maxCommentChars))

	// A suggestion replaces exactly the commented lines, so it only makes
	// sense on the new side. A fence inside it would break out of the block.
	if f.Suggestion != "" && f.Side == string(diff.Right) && !strings.Contains(f.Suggestion, "```") {
		suggestion := strings.TrimSuffix(strings.ReplaceAll(f.Suggestion, "<!--", "&lt;!--"), "\n")
		fmt.Fprintf(&b, "\n\n```suggestion\n%s\n```", truncate(suggestion, maxCommentChars))
	}
	fmt.Fprintf(&b, "\n\n%s", findingMarker(f.ID))

	return b.String()
}

// ReviewBody renders the review's top-level comment. run.Summary already
// lists summary-only findings, notes and files that were not reviewed.
func ReviewBody(run models.ReviewRun, inline int, slug string) string {
	var b strings.Builder
	b.WriteString("### MergeMind review\n\n")

	summary := strings.TrimSpace(run.Summary)
	switch {
	case summary != "":
		b.WriteString(sanitize(summary, maxReviewChars))
	case inline == 0:
		b.WriteString("No issues found.")
	}
	if inline > 0 {
		fmt.Fprintf(&b, "\n\nI left %d inline comment%s.", inline, plural(inline))
	}

	fmt.Fprintf(&b, "\n\n---\n<sub>Reviewed commit %s. Reply `@%s ignore` to a comment to stop it coming back, or comment `@%s review` to review again.</sub>\n\n%s",
		shortSHA(run.HeadSHA), slug, slug, runMarker(run.ID))

	return b.String()
}

// CheckResult is how a check finishes.
type CheckResult struct {
	Conclusion, Title, Summary string
}

const partialReviewStatusReason = "partial review: some changes could not be reviewed or verified"

// PublishedCheck is the check for a run whose review was published.
func PublishedCheck(run models.ReviewRun, findings []models.Finding, settings Settings) CheckResult {
	reported := 0
	worst := 0
	for _, f := range findings {
		if f.Status == models.FindingCandidate || f.Status == models.FindingPublished || f.Status == models.FindingSummaryOnly {
			reported++
			worst = max(worst, severityRank[f.Severity])
		}
	}

	res := CheckResult{Conclusion: "success", Title: "No issues found"}
	if reported > 0 {
		res.Conclusion = "neutral"
		res.Title = fmt.Sprintf("%d issue%s found", reported, plural(reported))
	}
	if threshold := severityRank[settings.FailCheckOn]; threshold > 0 && worst >= threshold {
		res.Conclusion = "failure"
	}
	res.Summary = truncate(sanitize(strings.TrimSpace(run.Summary), maxCheckChars), maxCheckChars)
	if res.Summary == "" {
		res.Summary = res.Title + "."
	}
	if run.StatusReason == partialReviewStatusReason {
		res.Conclusion = "failure"
		res.Title = "Partial review"
	}

	return res
}

// FinishedCheck is the check for a run that ended without a review.
func FinishedCheck(run models.ReviewRun) CheckResult {
	switch run.Status {
	case models.RunSuperseded:
		return CheckResult{Conclusion: "cancelled", Title: "Superseded", Summary: "A newer review replaced this one."}
	case models.RunSkipped:
		return CheckResult{Conclusion: "skipped", Title: "Not reviewed", Summary: capitalize(run.StatusReason) + "."}
	default:
		if run.StatusReason == partialReviewStatusReason {
			summary := strings.TrimSpace(run.Summary)
			if summary == "" {
				summary = capitalize(run.StatusReason) + "."
			}
			return CheckResult{Conclusion: "failure", Title: "Partial review", Summary: truncate(sanitize(summary, maxCheckChars), maxCheckChars)}
		}
		return CheckResult{Conclusion: "neutral", Title: "Review failed", Summary: capitalize(run.StatusReason) + "."}
	}
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func capitalize(s string) string {
	if s == "" {
		return "No reason was recorded"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
