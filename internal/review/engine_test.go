package review

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/diff"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
)

const goPatch = `@@ -1,3 +1,4 @@
 package main
-func f() {}
+func f(x *int) int {
+	return *x
+}`

// fakeLLM answers each stage with a function of the prompt.
type fakeLLM struct {
	mu       sync.Mutex
	requests []llm.Request
	review   func(user string) (string, error)
	verify   func(user string) (string, error)
}

func (f *fakeLLM) Complete(_ context.Context, req llm.Request) (*llm.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()

	answer := f.review
	if req.System == verifySystemPrompt {
		answer = f.verify
	}
	text, err := answer(req.User)
	resp := &llm.Response{Model: req.Model, CostMicro: 100, JSON: json.RawMessage(text)}
	if err != nil {
		var incomplete *llm.IncompleteError
		if errors.As(err, &incomplete) {
			incomplete.Response = resp
		}
		return nil, err
	}
	return resp, nil
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func finding(path string, start, end int, title, severity string) candidate {
	return candidate{Path: path, Side: "RIGHT", StartLine: start, EndLine: end, Category: "bug",
		Severity: severity, Confidence: 0.9, Title: title, Body: "body", Suggestion: "fix"}
}

func newEngine(f *fakeLLM) *Engine {
	return NewEngine(f, EngineConfig{ReviewModel: "claude-opus-5-5", Effort: "high"})
}

func selectOne(t *testing.T, path, patch string) []Batch {
	t.Helper()
	files, skipped := SelectFiles([]github.File{{Filename: path, Status: "modified", Patch: patch}}, ParseSettings(nil))
	if len(skipped) != 0 || len(files) != 1 {
		t.Fatalf("unexpected selection %v %v", files, skipped)
	}
	batches, _ := BuildBatches(files, 100_000)
	return batches
}

type recorder struct {
	mu     sync.Mutex
	stages []string
}

func (r *recorder) record(stage string, _ *llm.Response) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stages = append(r.stages, stage)
	return nil
}

func byTitle(findings []models.Finding) map[string]models.Finding {
	m := map[string]models.Finding{}
	for _, f := range findings {
		m[f.Title] = f
	}
	return m
}

func TestRunAppliesVerdictsAndPositions(t *testing.T) {
	fake := &fakeLLM{
		review: func(user string) (string, error) {
			if !strings.Contains(user, "+ R3 | \treturn *x") || !strings.Contains(user, "Title: Add f") {
				t.Errorf("review prompt lacks the annotated diff or title:\n%s", user)
			}
			return jsonOf(t, reviewOutput{Summary: "Adds f.", Findings: []candidate{
				finding("main.go", 3, 3, "nil dereference", "high"),
				finding("main.go", 2, 2, "false alarm", "medium"),
				finding("main.go", 40, 41, "outside the diff", "medium"),
				finding("main.go", 3, 9, "end past the hunk", "low"),
				finding("other.go", 1, 1, "unknown file", "high"),
			}}), nil
		},
		verify: func(user string) (string, error) {
			if !strings.Contains(user, `"title": "nil dereference"`) {
				t.Errorf("verify prompt lacks the findings:\n%s", user)
			}
			return jsonOf(t, verifyOutput{Verdicts: []verdict{
				{ID: 0, Verdict: "keep", Confidence: 0.95},
				{ID: 1, Verdict: "reject", Confidence: 0.2},
				{ID: 2, Verdict: "keep", Confidence: 0.9},
				{ID: 3, Verdict: "keep", Confidence: 0.8},
			}}), nil
		},
	}
	var rec recorder
	review := fake.review
	fake.review = func(user string) (string, error) {
		// Use another category so it is not a duplicate of the first finding.
		text, err := review(user)
		return strings.Replace(text, `"category":"bug","severity":"low"`, `"category":"performance","severity":"low"`, 1), err
	}
	res, err := newEngine(fake).Run(context.Background(), PRInfo{Title: "Add f"}, ParseSettings(nil), selectOne(t, "main.go", goPatch), nil, rec.record)
	if err != nil {
		t.Fatal(err)
	}

	if res.Summary != "Adds f." || len(res.Findings) != 4 {
		t.Fatalf("unexpected result %+v", res)
	}
	got := byTitle(res.Findings)
	if f := got["nil dereference"]; f.Status != models.FindingCandidate || f.Confidence != 0.95 || len(f.Fingerprint) != 64 {
		t.Errorf("unexpected kept finding %+v", f)
	}
	if got["false alarm"].Status != models.FindingRejected {
		t.Errorf("a rejected finding must be marked rejected: %+v", got["false alarm"])
	}
	if f := got["outside the diff"]; f.Status != models.FindingSummaryOnly || f.Suggestion != "" {
		t.Errorf("a finding outside the diff must go to the summary: %+v", f)
	}
	if f := got["end past the hunk"]; f.Status != models.FindingCandidate || f.EndLine != 3 {
		t.Errorf("an end line past the hunk must be clamped: %+v", f)
	}
	if res.Findings[0].Title != "nil dereference" {
		t.Errorf("findings must be ordered by severity, got %q first", res.Findings[0].Title)
	}
	if strings.Join(rec.stages, ",") != "review,verify" {
		t.Errorf("unexpected recorded stages %v", rec.stages)
	}
}

func TestRunSuppressesRepeatsAndCapsComments(t *testing.T) {
	fake := &fakeLLM{
		review: func(string) (string, error) {
			return jsonOf(t, reviewOutput{Findings: []candidate{
				finding("main.go", 3, 3, "a", "high"),
				finding("main.go", 3, 3, "a reworded", "high"), // same line and category
				finding("main.go", 2, 2, "b", "medium"),
				finding("main.go", 4, 4, "c", "low"),
			}}), nil
		},
		verify: func(string) (string, error) {
			var vs []verdict
			for i := range 4 {
				vs = append(vs, verdict{ID: i, Verdict: "keep", Confidence: 0.9})
			}
			return jsonOf(t, verifyOutput{Verdicts: vs}), nil
		},
	}
	batches := selectOne(t, "main.go", goPatch)
	settings := ParseSettings([]byte(`{"max_comments":1}`))

	res, err := newEngine(fake).Run(context.Background(), PRInfo{}, settings, batches, nil, (&recorder{}).record)
	if err != nil {
		t.Fatal(err)
	}
	got := byTitle(res.Findings)
	if got["a"].Status != models.FindingCandidate || got["a reworded"].Status != models.FindingSuppressed ||
		got["b"].Status != models.FindingSummaryOnly || got["c"].Status != models.FindingSummaryOnly {
		t.Errorf("unexpected statuses %+v", got)
	}

	// The same finding on a later run is not repeated.
	prior := map[string]bool{got["a"].Fingerprint: true}
	res, err = newEngine(fake).Run(context.Background(), PRInfo{}, settings, batches, prior, (&recorder{}).record)
	if err != nil {
		t.Fatal(err)
	}
	if s := byTitle(res.Findings)["a"].Status; s != models.FindingSuppressed {
		t.Errorf("a published finding must be suppressed, got %s", s)
	}
}

func TestMissingVerdictRejects(t *testing.T) {
	fake := &fakeLLM{
		review: func(string) (string, error) {
			return jsonOf(t, reviewOutput{Findings: []candidate{finding("main.go", 3, 3, "a", "high")}}), nil
		},
		verify: func(string) (string, error) {
			return jsonOf(t, verifyOutput{Verdicts: []verdict{{ID: 99, Verdict: "keep", Confidence: 1}}}), nil
		},
	}
	res, err := newEngine(fake).Run(context.Background(), PRInfo{}, ParseSettings(nil), selectOne(t, "main.go", goPatch), nil, (&recorder{}).record)
	if err != nil {
		t.Fatal(err)
	}
	if res.Findings[0].Status != models.FindingRejected {
		t.Errorf("an unverified finding must be rejected, got %s", res.Findings[0].Status)
	}
}

func TestIncompleteAndFailedRequests(t *testing.T) {
	refused := &fakeLLM{review: func(string) (string, error) {
		return "", &llm.IncompleteError{Reason: "refused"}
	}}
	var rec recorder
	_, err := newEngine(refused).Run(context.Background(), PRInfo{}, ParseSettings(nil), selectOne(t, "main.go", goPatch), nil, rec.record)
	if err == nil {
		t.Error("a run where nothing could be reviewed must fail")
	}
	if len(rec.stages) != 1 {
		t.Error("the cost of a refused request must still be recorded")
	}

	limited := &fakeLLM{review: func(string) (string, error) {
		return "", &llm.RateLimitError{Err: errors.New("429")}
	}}
	_, err = newEngine(limited).Run(context.Background(), PRInfo{}, ParseSettings(nil), selectOne(t, "main.go", goPatch), nil, (&recorder{}).record)
	var rl *llm.RateLimitError
	if !errors.As(err, &rl) {
		t.Errorf("got %v, want the rate limit error", err)
	}

	malformed := &fakeLLM{review: func(string) (string, error) {
		return "", &llm.IncompleteError{Reason: "output is not valid JSON", InvalidOutput: true}
	}}
	_, err = newEngine(malformed).Run(context.Background(), PRInfo{}, ParseSettings(nil),
		selectOne(t, "main.go", goPatch), nil, (&recorder{}).record)
	if !errors.Is(err, llm.ErrInvalidResponse) {
		t.Errorf("got %v, want malformed model output to be a permanent format error", err)
	}
}

func TestRequiresPartialStatusForUnreviewedFiles(t *testing.T) {
	tests := []struct {
		reason string
		want   bool
	}{
		{reason: "ignored by path rules", want: false},
		{reason: "no text diff", want: false},
		{reason: "file exceeded the review request budget", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.reason, func(t *testing.T) {
			got := requiresPartialStatus([]Skipped{{Path: "file.go", Reason: tt.reason}})
			if got != tt.want {
				t.Errorf("requiresPartialStatus() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRunKeepsSuccessfulBatchesWhenAnotherFails(t *testing.T) {
	fake := &fakeLLM{
		review: func(user string) (string, error) {
			if strings.Contains(user, `path="bad.go"`) {
				return "", errors.New("provider request failed")
			}
			return `{"summary":"The good file was reviewed.","findings":[]}`, nil
		},
	}
	batches := append(selectOne(t, "good.go", goPatch), selectOne(t, "bad.go", goPatch)...)

	result, err := newEngine(fake).Run(context.Background(), PRInfo{}, ParseSettings(nil), batches, nil, (&recorder{}).record)
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary != "The good file was reviewed." {
		t.Errorf("successful batch result was lost: %q", result.Summary)
	}
	if len(result.Notes) != 1 || !strings.Contains(result.Notes[0], "bad.go") {
		t.Errorf("partial failure was not reported clearly: %v", result.Notes)
	}
	if !result.Partial {
		t.Error("a result with an unreviewed batch must be marked partial")
	}
}

func TestBuildBatchesUsesFullRequestBudget(t *testing.T) {
	const lineCount = 300
	patch := fmt.Sprintf("@@ -0,0 +1,%d @@\n", lineCount)
	for range lineCount {
		patch += "+" + strings.Repeat("x", 120) + "\n"
	}
	files, skipped := SelectFiles([]github.File{{Filename: "large.go", Status: "added", Patch: patch}}, ParseSettings(nil))
	if len(skipped) != 0 {
		t.Fatalf("large diff was skipped before batching: %v", skipped)
	}

	engine := NewEngine(&fakeLLM{}, EngineConfig{
		ReviewModel: "claude-opus-5-5", RequestTokenBudget: 7000,
	})
	if engine.cfg.MaxOutputTokens != 2800 {
		t.Fatalf("got %d completion tokens for a 7000-token request budget; want 2800",
			engine.cfg.MaxOutputTokens)
	}
	pr := PRInfo{Repo: "owner/repo", Number: 1, Title: "Large change"}
	batches, skipped, err := engine.BuildBatches(files, 100_000, pr, ParseSettings(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 || len(batches) < 2 {
		t.Fatalf("expected the large diff to split without omission, got %d batches and skipped %v", len(batches), skipped)
	}
	for i, batch := range batches {
		estimated := estimateRequestTokens(reviewSystemPrompt, reviewPrompt(pr, ParseSettings(nil), batch),
			reviewSchema, engine.cfg.MaxOutputTokens)
		if estimated > engine.cfg.RequestTokenBudget {
			t.Errorf("batch %d estimated at %d tokens, over the %d-token request budget",
				i+1, estimated, engine.cfg.RequestTokenBudget)
		}
	}
}

func TestCompleteRejectsOverBudgetBeforeSending(t *testing.T) {
	fake := &fakeLLM{review: func(string) (string, error) {
		return `{"summary":"unexpected","findings":[]}`, nil
	}}
	engine := NewEngine(fake, EngineConfig{
		ReviewModel: "claude-opus-5-5", MaxOutputTokens: 100, RequestTokenBudget: 500,
	})
	var out reviewOutput
	ok, err := engine.complete(context.Background(), StageReview, engine.cfg.ReviewModel,
		reviewSystemPrompt, strings.Repeat("x", 3000), reviewSchema, &out, nil, 1, 1, 1)
	if err == nil || ok {
		t.Fatalf("got ok=%v err=%v, want a preflight rejection", ok, err)
	}
	if len(fake.requests) != 0 {
		t.Errorf("sent %d requests despite exceeding the token budget", len(fake.requests))
	}
}

func TestDecodeStructuredOutputRequiresValidSchemaShape(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "valid review",
			raw:  `{"summary":"Reviewed","findings":[]}`,
		},
		{
			name: "missing required root field",
			raw:  `{"summary":"Reviewed"}`,
			want: "findings",
		},
		{
			name: "invalid JSON",
			raw:  `{"summary":`,
			want: "decode structured response",
		},
		{
			name: "unknown property",
			raw:  `{"summary":"Reviewed","findings":[],"extra":true}`,
			want: "unknown field",
		},
		{
			name: "invalid enum",
			raw: `{"summary":"Reviewed","findings":[{"path":"a.go","side":"RIGHT","start_line":1,"end_line":1,` +
				`"category":"unknown","severity":"high","confidence":0.9,"title":"Bug","body":"Details","suggestion":""}]}`,
			want: "invalid category or severity",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output reviewOutput
			err := decodeStructuredOutput(json.RawMessage(tt.raw), &output)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("valid output rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestLargeFileChunksKeepOriginalLineNumbers(t *testing.T) {
	const lineCount = 120
	patch := fmt.Sprintf("@@ -0,0 +1,%d @@\n", lineCount)
	for range lineCount {
		patch += "+" + strings.Repeat("x", 60) + "\n"
	}
	files, skipped := SelectFiles([]github.File{{Filename: "large.go", Status: "added", Patch: patch}}, ParseSettings(nil))
	if len(skipped) != 0 {
		t.Fatalf("unexpected selection skips: %v", skipped)
	}
	batches, skipped := BuildBatchesWithLimit(files, 100_000, 900)
	if len(skipped) != 0 || len(batches) < 2 {
		t.Fatalf("expected split chunks with no omitted lines, got %d batches and %v", len(batches), skipped)
	}

	seen := map[int]bool{}
	for _, batch := range batches {
		if batch.tokens() > 900 {
			t.Errorf("chunk has %d tokens, over 900", batch.tokens())
		}
		for _, file := range batch.Files {
			for _, hunk := range file.Patch.Hunks {
				for _, line := range hunk.Lines {
					if line.Kind == diff.Added {
						seen[line.NewNo] = true
						if !file.Patch.Commentable(diff.Right, line.NewNo, line.NewNo) {
							t.Errorf("split chunk lost the commentable location for line %d", line.NewNo)
						}
					}
				}
			}
		}
	}
	for line := 1; line <= lineCount; line++ {
		if !seen[line] {
			t.Errorf("new diff line %d was lost while splitting", line)
		}
	}
}

func TestOversizedDiffLineIsExplicitlySkipped(t *testing.T) {
	patch := "@@ -0,0 +1,1 @@\n+" + strings.Repeat("x", 3000)
	files, skipped := SelectFiles([]github.File{{Filename: "huge-line.go", Status: "added", Patch: patch}}, ParseSettings(nil))
	if len(skipped) != 0 {
		t.Fatalf("unexpected file selection skip: %v", skipped)
	}
	batches, skipped := BuildBatchesWithLimit(files, 100_000, 500)
	if len(batches) != 0 || len(skipped) != 1 || skipped[0].Path != "huge-line.go" ||
		!strings.Contains(skipped[0].Reason, "exceeds the per-request token allowance") {
		t.Errorf("oversized line was not reported: batches=%v skipped=%v", batches, skipped)
	}
}

func TestNoFindingsSkipsVerification(t *testing.T) {
	fake := &fakeLLM{review: func(string) (string, error) {
		return `{"summary":"Looks fine.","findings":[]}`, nil
	}}
	res, err := newEngine(fake).Run(context.Background(), PRInfo{}, ParseSettings(nil), selectOne(t, "main.go", goPatch), nil, (&recorder{}).record)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.requests) != 1 || len(res.Findings) != 0 || res.Summary != "Looks fine." {
		t.Errorf("unexpected result %+v after %d requests", res, len(fake.requests))
	}
}

func TestSelectFiles(t *testing.T) {
	files, skipped := SelectFiles([]github.File{
		{Filename: "main.go", Status: "modified", Patch: goPatch},
		{Filename: "go.sum", Status: "modified", Patch: goPatch},
		{Filename: "web/vendor/lib.js", Status: "added", Patch: goPatch},
		{Filename: "logo.png", Status: "added"},
		{Filename: "old.go", Status: "removed", Patch: "@@ -1 +0,0 @@\n-x"},
		{Filename: "docs/gen/api.md", Status: "added", Patch: goPatch},
		{Filename: "broken.go", Status: "modified", Patch: "garbage"},
	}, ParseSettings([]byte(`{"ignore_paths":["docs/gen/**"]}`)))

	if len(files) != 1 || files[0].Path != "main.go" {
		t.Errorf("unexpected selection %+v", files)
	}
	if len(skipped) != 5 {
		t.Errorf("want 5 skipped files, got %+v", skipped)
	}
}

func TestBuildBatchesRespectsLimits(t *testing.T) {
	big := "@@ -1,1 +1,2000 @@\n" + strings.Repeat("+line of code that is fairly long\n", 2000)
	var inputs []github.File
	for _, name := range []string{"a.go", "b.go", "c.go", "d.go"} {
		inputs = append(inputs, github.File{Filename: name, Status: "added", Patch: big})
	}
	files, _ := SelectFiles(inputs, ParseSettings(nil))

	batches, skipped := BuildBatches(files, 80_000)
	seen := map[string]bool{}
	for _, b := range batches {
		if b.tokens() > maxBatchTokens {
			t.Errorf("batch of %d tokens exceeds the limit", b.tokens())
		}
		for _, file := range b.Files {
			seen[file.Path] = true
		}
	}
	for _, excluded := range skipped {
		seen[excluded.Path] = true
	}
	if len(seen) != 4 || len(skipped) == 0 {
		t.Errorf("not every input file was accounted for: seen=%v skipped=%v", seen, skipped)
	}
}

func TestMatchGlob(t *testing.T) {
	tests := []struct {
		pattern, name string
		want          bool
	}{
		{"**/go.sum", "go.sum", true},
		{"**/go.sum", "a/b/go.sum", true},
		{"*.min.js", "web/app.min.js", true},
		{"docs/**", "docs/a/b.md", true},
		{"docs/**", "src/docs.md", false},
		{"**/vendor/**", "vendor/x.go", true},
		{"src/*.go", "src/a/b.go", false},
	}
	for _, tt := range tests {
		if got := matchGlob(tt.pattern, tt.name); got != tt.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestParseSettingsFallsBack(t *testing.T) {
	s := ParseSettings([]byte(`{"min_severity":"urgent","min_confidence":3,"max_comments":0,"instructions":"` + strings.Repeat("x", 3000) + `"}`))
	if s.MinSeverity != "low" || s.MinConfidence != 0.7 || s.MaxComments != 10 || len(s.Instructions) != maxInstructions {
		t.Errorf("invalid settings must fall back to defaults: %+v", s)
	}
	if s := ParseSettings([]byte(`not json`)); s.MaxComments != 10 {
		t.Errorf("unparsable settings must use defaults: %+v", s)
	}
}

func TestEstimateCoversBothStages(t *testing.T) {
	e := newEngine(&fakeLLM{})
	est, err := e.EstimateMicro(selectOne(t, "main.go", goPatch))
	if err != nil {
		t.Fatal(err)
	}
	// Two requests, each allowed 16000 output tokens at $20 per million.
	if est < 2*16_000*20 {
		t.Errorf("estimate %d is too low", est)
	}
}
