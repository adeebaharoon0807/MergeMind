//go:build integration

package review

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
	"gorm.io/gorm"
)

const (
	headSHA = "head1"
	oldSHA  = "old1"
)

// fakeRepo serves the GitHub endpoints a review uses.
type fakeRepo struct {
	mu       sync.Mutex
	head     string
	state    string
	compared bool

	// configs maps a commit to the .mergemind.yml it holds.
	configs map[string]string

	// Publishing.
	reject422    bool // refuse reviews that have inline comments
	reviews      []github.Review
	posts        []github.ReviewRequest
	comments     map[int64][]github.PostedComment
	checksMade   []github.CheckRun
	checkUpdates []github.CheckRun
}

func (f *fakeRepo) set(change func(f *fakeRepo)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeRepo) wasCompared() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.compared
}

func (f *fakeRepo) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"token": "tok", "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /repos/acme/widgets/pulls/7", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		write(w, map[string]any{
			"number": 7, "state": f.state, "title": "Add f", "body": "Adds a helper.",
			"user": map[string]any{"login": "octocat"},
			"head": map[string]any{"sha": f.head, "ref": "feature"},
			"base": map[string]any{"sha": "base1", "ref": "main"},
		})
	})
	mux.HandleFunc("GET /repos/acme/widgets/pulls/7/files", func(w http.ResponseWriter, r *http.Request) {
		write(w, []github.File{
			{Filename: "main.go", Status: "modified", Patch: goPatch},
			{Filename: "go.sum", Status: "modified", Patch: goPatch},
		})
	})
	mux.HandleFunc("GET /repos/acme/widgets/compare/{spec}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.compared = true
		f.mu.Unlock()
		if r.PathValue("spec") != oldSHA+"..."+headSHA {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		write(w, map[string]any{"status": "ahead", "files": []github.File{{Filename: "main.go", Status: "modified", Patch: goPatch}}})
	})
	mux.HandleFunc("GET /repos/acme/widgets/contents/main.go", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != headSHA {
			t.Errorf("content fetched at %q", r.URL.Query().Get("ref"))
		}
		content := "package main\nfunc f(x *int) int {\n\treturn *x\n}\n"
		write(w, map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))})
	})
	mux.HandleFunc("GET /repos/acme/widgets/contents/.mergemind.yml", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		content, ok := f.configs[r.URL.Query().Get("ref")]
		f.mu.Unlock()
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		write(w, map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))})
	})
	mux.HandleFunc("POST /repos/acme/widgets/check-runs", func(w http.ResponseWriter, r *http.Request) {
		var c github.CheckRun
		_ = json.NewDecoder(r.Body).Decode(&c)
		f.mu.Lock()
		f.checksMade = append(f.checksMade, c)
		f.mu.Unlock()
		write(w, map[string]any{"id": 500})
	})
	mux.HandleFunc("PATCH /repos/acme/widgets/check-runs/500", func(w http.ResponseWriter, r *http.Request) {
		var c github.CheckRun
		_ = json.NewDecoder(r.Body).Decode(&c)
		f.mu.Lock()
		f.checkUpdates = append(f.checkUpdates, c)
		f.mu.Unlock()
		write(w, map[string]any{})
	})
	mux.HandleFunc("GET /repos/acme/widgets/pulls/7/reviews", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		write(w, append([]github.Review{}, f.reviews...))
	})
	mux.HandleFunc("POST /repos/acme/widgets/pulls/7/reviews", func(w http.ResponseWriter, r *http.Request) {
		var req github.ReviewRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.posts = append(f.posts, req)
		if f.reject422 && len(req.Comments) > 0 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			write(w, map[string]any{"message": "Line could not be resolved"})
			return
		}
		id := int64(900 + len(f.reviews))
		f.reviews = append(f.reviews, github.Review{ID: id, Body: req.Body, User: github.User{Login: "mergemind[bot]", Type: "Bot"}})
		if f.comments == nil {
			f.comments = map[int64][]github.PostedComment{}
		}
		for i, c := range req.Comments {
			f.comments[id] = append(f.comments[id], github.PostedComment{ID: id*100 + int64(i), Body: c.Body, Path: c.Path})
		}
		write(w, map[string]any{"id": id, "body": req.Body})
	})
	mux.HandleFunc("GET /repos/acme/widgets/pulls/7/reviews/{id}/comments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var id int64
		_, _ = fmt.Sscan(r.PathValue("id"), &id)
		write(w, append([]github.PostedComment{}, f.comments[id]...))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// snapshot returns a copy of the publishing state.
func (f *fakeRepo) snapshot() fakeRepo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fakeRepo{
		reviews: append([]github.Review{}, f.reviews...), posts: append([]github.ReviewRequest{}, f.posts...),
		checksMade: append([]github.CheckRun{}, f.checksMade...), checkUpdates: append([]github.CheckRun{}, f.checkUpdates...),
	}
}

type runEnv struct {
	store  *repository.Store
	db     *gorm.DB
	gh     *fakeRepo
	app    *github.App
	llm    *fakeLLM
	tenant models.Installation
	pr     models.PullRequest
	run    models.ReviewRun
	limit  int64
}

func newRunEnv(t *testing.T) *runEnv {
	t.Helper()
	ctx := t.Context()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	db := testutil.OpenDB(t, testutil.DatabaseURL(t))
	store := repository.New(db)
	gh := &fakeRepo{head: headSHA, state: "open"}
	e := &runEnv{store: store, db: db, gh: gh, app: github.NewApp(1, key, gh.serve(t), nil), limit: 10_000_000}

	e.tenant = models.Installation{GitHubID: 777, AccountID: 1, AccountLogin: "acme", AccountType: "Organization"}
	mustDo(t, store.UpsertInstallation(ctx, &e.tenant))
	repo := models.Repository{InstallationID: e.tenant.ID, GitHubID: 5001, Name: "widgets", FullName: "acme/widgets", DefaultBranch: "main"}
	mustDo(t, store.UpsertRepository(ctx, &repo))
	e.pr = models.PullRequest{RepositoryID: repo.ID, Number: 7, AuthorLogin: "octocat", HeadSHA: headSHA, BaseSHA: "base1",
		BaseRef: "main", State: models.PullRequestOpen, GitHubUpdatedAt: time.Now()}
	_, err = store.UpsertPullRequest(ctx, &e.pr)
	mustDo(t, err)
	e.run = models.ReviewRun{PullRequestID: e.pr.ID, HeadSHA: headSHA, Trigger: models.TriggerOpened}
	_, err = store.CreateRun(ctx, repository.InstallationScope(e.tenant.ID), &e.run)
	mustDo(t, err)

	e.llm = &fakeLLM{
		review: func(user string) (string, error) {
			return jsonOf(t, reviewOutput{Summary: "Adds f.", Findings: []candidate{
				finding("main.go", 3, 3, "nil dereference", "high"),
				finding("main.go", 2, 2, "false alarm", "low"),
			}}), nil
		},
		verify: func(string) (string, error) {
			return jsonOf(t, verifyOutput{Verdicts: []verdict{
				{ID: 0, Verdict: "keep", Confidence: 0.9},
				{ID: 1, Verdict: "reject", Confidence: 0.1},
			}}), nil
		},
	}
	return e
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (e *runEnv) runner() *Runner {
	engine := NewEngine(e.llm, EngineConfig{ReviewModel: "claude-opus-5-5", Effort: "high"})
	return NewRunner(e.store, e.app, engine, testutil.Logger(), RunnerConfig{
		MonthlyBudgetMicroUSD: e.limit, MaxDiffTokens: 200_000,
	})
}

func (e *runEnv) handle(t *testing.T) error {
	t.Helper()
	raw, _ := json.Marshal(queue.RunReviewPayload{RunID: e.run.ID})
	return e.runner().Handle(t.Context(), raw)
}

func (e *runEnv) reload(t *testing.T) models.ReviewRun {
	t.Helper()
	var run models.ReviewRun
	mustDo(t, e.db.First(&run, e.run.ID).Error)
	return run
}

func (e *runEnv) usage(t *testing.T) *models.UsagePeriod {
	t.Helper()
	p, err := e.store.UsagePeriod(t.Context(), e.tenant.ID, time.Now())
	if errors.Is(err, repository.ErrNotFound) {
		return &models.UsagePeriod{}
	}
	mustDo(t, err)
	return p
}

func (e *runEnv) count(t *testing.T, model any, where ...any) int64 {
	t.Helper()
	var n int64
	q := e.db.Model(model)
	if len(where) > 0 {
		q = q.Where(where[0], where[1:]...)
	}
	mustDo(t, q.Count(&n).Error)
	return n
}

func TestRunStoresFindingsAndSettles(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.handle(t))

	run := e.reload(t)
	if run.Status != models.RunPublishing || run.Mode != models.ModeFull || run.PromptVersion != PromptVersion ||
		run.Model != "claude-opus-5-5" {
		t.Fatalf("unexpected run %+v", run)
	}
	if run.CostMicroUSD != 200 || run.ReservedMicroUSD != 0 {
		t.Errorf("unexpected run cost %d, reserved %d", run.CostMicroUSD, run.ReservedMicroUSD)
	}
	if !strings.Contains(run.Summary, "Adds f.") || !strings.Contains(run.Summary, "`go.sum`: ignored by path rules") {
		t.Errorf("unexpected summary %q", run.Summary)
	}

	var findings []models.Finding
	mustDo(t, e.db.Where("run_id = ?", run.ID).Order("id").Find(&findings).Error)
	if len(findings) != 2 || findings[0].Status != models.FindingCandidate || findings[1].Status != models.FindingRejected {
		t.Errorf("unexpected findings %+v", findings)
	}
	if n := e.count(t, &models.LLMCall{}, "run_id = ?", run.ID); n != 2 {
		t.Errorf("want 2 recorded model calls, got %d", n)
	}
	if n := e.count(t, &models.OutboxMessage{}, "task_type = ?", string(queue.TaskPublishReview)); n != 1 {
		t.Errorf("want one publish task, got %d", n)
	}
	if p := e.usage(t); p.SpentMicroUSD != 200 || p.ReservedMicroUSD != 0 || p.RunCount != 1 {
		t.Errorf("unexpected usage %+v", p)
	}
	// The review prompt included the file content fetched from GitHub.
	if !strings.Contains(e.llm.requests[0].User, "<full_content>\n1| package main") {
		t.Error("the review prompt lacks the file content")
	}

	// A repeated task does nothing.
	mustDo(t, e.handle(t))
	if n := e.count(t, &models.LLMCall{}); n != 2 {
		t.Errorf("a repeated task called the model again: %d calls", n)
	}

}

func TestIncrementalReviewUsesCompare(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.db.Model(&models.PullRequest{}).Where("id = ?", e.pr.ID).Update("last_reviewed_sha", oldSHA).Error)

	mustDo(t, e.handle(t))
	if run := e.reload(t); run.Mode != models.ModeIncremental || run.Status != models.RunPublishing {
		t.Errorf("unexpected run %+v", run)
	}
	if !e.gh.wasCompared() {
		t.Error("the compare API was not used")
	}
}

func TestBudgetExhaustedSkips(t *testing.T) {
	e := newRunEnv(t)
	e.limit = 1

	mustDo(t, e.handle(t))
	run := e.reload(t)
	if run.Status != models.RunSkipped || !strings.Contains(run.StatusReason, "budget") {
		t.Errorf("unexpected run %+v", run)
	}
	if len(e.llm.requests) != 0 {
		t.Error("the model must not be called without budget")
	}
}

func TestNewerCommitSkips(t *testing.T) {
	e := newRunEnv(t)
	e.gh.set(func(f *fakeRepo) { f.head = "head2" })

	mustDo(t, e.handle(t))
	if run := e.reload(t); run.Status != models.RunSkipped || run.StatusReason != "pull request has newer commits" {
		t.Errorf("unexpected run %+v", run)
	}
}

func TestSupersededDuringReviewStops(t *testing.T) {
	e := newRunEnv(t)
	review := e.llm.review
	e.llm.review = func(user string) (string, error) {
		// A push arrives while the model is working.
		newer := models.ReviewRun{PullRequestID: e.pr.ID, HeadSHA: "head2", Trigger: models.TriggerSynchronize}
		if _, err := e.store.CreateRun(context.Background(), repository.InstallationScope(e.tenant.ID), &newer); err != nil {
			t.Error(err)
		}
		return review(user)
	}

	mustDo(t, e.handle(t))
	run := e.reload(t)
	if run.Status != models.RunSuperseded {
		t.Errorf("got %s, want superseded", run.Status)
	}
	if n := e.count(t, &models.Finding{}); n != 0 {
		t.Errorf("a superseded run stored %d findings", n)
	}
	if len(e.llm.requests) != 1 {
		t.Errorf("verification ran after the run was superseded")
	}
	if p := e.usage(t); p.ReservedMicroUSD != 0 || p.SpentMicroUSD != 100 {
		t.Errorf("the superseded run's budget was not settled: %+v", p)
	}
}

func TestRateLimitReleasesLeaseAndRetries(t *testing.T) {
	e := newRunEnv(t)
	review := e.llm.review
	limited := true
	e.llm.review = func(user string) (string, error) {
		if limited {
			return "", &llm.RateLimitError{RetryAfter: 42 * time.Second, Err: errors.New("429")}
		}
		return review(user)
	}

	err := e.handle(t)
	var retry *queue.RetryAfterError
	if !errors.As(err, &retry) || retry.After != 42*time.Second {
		t.Fatalf("got %v, want a retry after 42s", err)
	}
	run := e.reload(t)
	if run.Status != models.RunRunning || run.LeaseExpiresAt == nil || run.LeaseExpiresAt.After(time.Now()) {
		t.Errorf("the lease must be released: %+v", run)
	}
	if run.ReservedMicroUSD == 0 {
		t.Error("the reservation must be kept for the retry")
	}

	limited = false
	mustDo(t, e.handle(t))
	run = e.reload(t)
	if run.Status != models.RunPublishing || run.Attempt != 2 {
		t.Errorf("unexpected run after retry %+v", run)
	}
	if p := e.usage(t); p.ReservedMicroUSD != 0 || p.SpentMicroUSD != 200 || p.RunCount != 1 {
		t.Errorf("unexpected usage after retry %+v", p)
	}
}

func TestInvalidRequestFailsTheRun(t *testing.T) {
	e := newRunEnv(t)
	e.llm.review = func(string) (string, error) {
		return "", llm.ErrInvalidRequest
	}

	mustDo(t, e.handle(t))
	run := e.reload(t)
	if run.Status != models.RunFailed || run.StatusReason != "the AI model rejected the review request" {
		t.Errorf("unexpected run %+v", run)
	}
	if p := e.usage(t); p.ReservedMicroUSD != 0 {
		t.Errorf("a failed run must release its reservation: %+v", p)
	}
}

func TestFinalizeTaskFailureSettlesRunIdempotently(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.store.StartRun(t.Context(), e.run.ID, runLease))
	ok, err := e.store.ReserveBudget(t.Context(), e.tenant.ID, e.run.ID, 500, e.limit)
	mustDo(t, err)
	if !ok {
		t.Fatal("budget reservation refused")
	}

	payload, err := json.Marshal(queue.RunReviewPayload{RunID: e.run.ID})
	mustDo(t, err)
	runner := e.runner()
	mustDo(t, runner.FinalizeTaskFailure(t.Context(), payload, "review task expired"))
	mustDo(t, runner.FinalizeTaskFailure(t.Context(), payload, "review task expired"))

	run := e.reload(t)
	if run.Status != models.RunFailed || run.StatusReason != "review task expired" || run.ReservedMicroUSD != 0 {
		t.Errorf("unexpected terminal run %+v", run)
	}
	if p := e.usage(t); p.ReservedMicroUSD != 0 || p.SpentMicroUSD != 0 || p.RunCount != 1 {
		t.Errorf("terminal settlement was not idempotent: %+v", p)
	}
	if n := e.count(t, &models.OutboxMessage{}, "task_type = ?", string(queue.TaskPublishReview)); n != 1 {
		t.Errorf("want one check-closing task, got %d", n)
	}
}

func TestFinalizeTaskFailureLeavesLaterRunStateAlone(t *testing.T) {
	e := newRunEnv(t)
	mustDo(t, e.store.StartRun(t.Context(), e.run.ID, runLease))
	mustDo(t, e.store.TransitionRun(t.Context(), e.run.ID, models.RunRunning, models.RunPublishing, ""))

	payload, err := json.Marshal(queue.RunReviewPayload{RunID: e.run.ID})
	mustDo(t, err)
	mustDo(t, e.runner().FinalizeTaskFailure(t.Context(), payload, "task expired"))

	if run := e.reload(t); run.Status != models.RunPublishing {
		t.Errorf("later valid state was changed to %s", run.Status)
	}
}

func TestClosedPullRequestSkips(t *testing.T) {
	e := newRunEnv(t)
	e.gh.set(func(f *fakeRepo) { f.state = "closed" })

	mustDo(t, e.handle(t))
	if run := e.reload(t); run.Status != models.RunSkipped {
		t.Errorf("unexpected run %+v", run)
	}
}

func TestRepoConfigFromBaseCommitIsUsed(t *testing.T) {
	e := newRunEnv(t)
	e.gh.set(func(f *fakeRepo) {
		f.configs = map[string]string{
			"base1": "ignore_paths:\n  - main.go\n",
			// The pull request's own head cannot change the rules.
			headSHA: "ignore_paths: []\n",
		}
	})

	mustDo(t, e.handle(t))
	run := e.reload(t)
	if run.Status != models.RunSkipped || run.StatusReason != "no reviewable changes" {
		t.Errorf("the base commit's ignore_paths must apply: %+v", run)
	}
}

func TestInvalidRepoConfigIsIgnoredWithNote(t *testing.T) {
	e := newRunEnv(t)
	e.gh.set(func(f *fakeRepo) { f.configs = map[string]string{"base1": "max_comments: [\n"} })

	mustDo(t, e.handle(t))
	run := e.reload(t)
	if run.Status != models.RunPublishing || !strings.Contains(run.Summary, "`.mergemind.yml` was ignored: it is not valid YAML") {
		t.Errorf("unexpected run %+v", run)
	}
}
