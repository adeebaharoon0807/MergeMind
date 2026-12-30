//go:build integration

package webhook

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
	"gorm.io/gorm"
)

const (
	installID = 777
	repoID    = 5001
	shaA      = "1111111111111111111111111111111111111111"
	shaB      = "2222222222222222222222222222222222222222"
)

var t0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

// fakeGitHub serves the few endpoints the processor uses.
type fakeGitHub struct {
	mu        sync.Mutex
	gone      bool // the installation was uninstalled
	suspended bool
	repos     []github.Repository
	reactions []string // "<kind>/<comment id>:<content>"
}

func (f *fakeGitHub) reacted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.reactions...)
}

func (f *fakeGitHub) set(change func(f *fakeGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeGitHub) serve(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.gone {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		in := map[string]any{"id": installID, "account": map[string]any{"id": 9001, "login": "acme", "type": "Organization"}}
		if f.suspended {
			in["suspended_at"] = t0
		}
		_ = json.NewEncoder(w).Encode(in)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok", "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"repositories": f.repos})
	})
	// Users named "writer..." can write; everyone else can only read.
	mux.HandleFunc("GET /repos/acme/widgets/collaborators/{user}/permission", func(w http.ResponseWriter, r *http.Request) {
		perm := "read"
		if strings.HasPrefix(r.PathValue("user"), "writer") {
			perm = "write"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"permission": perm})
	})
	mux.HandleFunc("POST /repos/acme/widgets/{kind}/comments/{id}/reactions", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.reactions = append(f.reactions, r.PathValue("kind")+"/"+r.PathValue("id")+":"+body["content"])
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

type env struct {
	store *repository.Store
	db    *gorm.DB
	p     *Processor
	gh    *fakeGitHub
	n     int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	db := testutil.OpenDB(t, testutil.DatabaseURL(t))
	store := repository.New(db)
	gh := &fakeGitHub{}
	app := github.NewApp(1, key, gh.serve(t), nil)
	return &env{store: store, db: db, p: NewProcessor(store, app, testutil.Logger(), "mergemind"), gh: gh}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// receive stores a delivery as the API would and returns its ID.
func (e *env) receive(t *testing.T, event string, payload []byte) string {
	t.Helper()
	e.n++
	id := fmt.Sprintf("delivery-%d", e.n)
	_, err := e.store.InsertDelivery(t.Context(), &models.WebhookDelivery{DeliveryID: id, Event: event, Payload: payload})
	must(t, err)
	return id
}

func (e *env) process(t *testing.T, deliveryID string) error {
	t.Helper()
	raw, _ := json.Marshal(queue.ProcessWebhookPayload{DeliveryID: deliveryID})
	return e.p.Handle(t.Context(), raw)
}

// deliver receives and processes an event and returns the delivery.
func (e *env) deliver(t *testing.T, event string, payload []byte) *models.WebhookDelivery {
	t.Helper()
	id := e.receive(t, event, payload)
	must(t, e.process(t, id))
	d, err := e.store.Delivery(t.Context(), id)
	must(t, err)
	return d
}

func (e *env) runs(t *testing.T) []models.ReviewRun {
	t.Helper()
	var runs []models.ReviewRun
	must(t, e.db.Order("id").Find(&runs).Error)
	return runs
}

func (e *env) tasks(t *testing.T, taskType queue.TaskType) []models.OutboxMessage {
	t.Helper()
	var msgs []models.OutboxMessage
	must(t, e.db.Where("task_type = ?", string(taskType)).Order("created_at").Find(&msgs).Error)
	return msgs
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	must(t, err)
	return raw
}

// prEvent builds a pull_request event from the fixture with the given changes.
func prEvent(t *testing.T, action, sha string, updated time.Time, edit func(pr map[string]any)) []byte {
	t.Helper()
	var event map[string]any
	must(t, json.Unmarshal(fixture(t, "pull_request_opened.json"), &event))
	event["action"] = action
	pr := event["pull_request"].(map[string]any)
	pr["head"].(map[string]any)["sha"] = sha
	pr["updated_at"] = updated.Format(time.RFC3339)
	if edit != nil {
		edit(pr)
	}
	raw, err := json.Marshal(event)
	must(t, err)
	return raw
}

func (e *env) install(t *testing.T) {
	t.Helper()
	if d := e.deliver(t, "installation", fixture(t, "installation_created.json")); d.Status != models.DeliveryProcessed {
		t.Fatalf("install: %s %s", d.Status, d.Error)
	}
}

func TestInstallThenOpenCreatesRun(t *testing.T) {
	e := newEnv(t)
	e.install(t)

	in, err := e.store.InstallationByGitHubID(t.Context(), installID)
	must(t, err)
	if in.Status != models.InstallationActive || in.AccountLogin != "acme" || in.AccountType != "Organization" {
		t.Errorf("unexpected installation %+v", in)
	}
	repos, err := e.store.Repositories(t.Context(), repository.InstallationScope(in.ID))
	must(t, err)
	if len(repos) != 1 || repos[0].FullName != "acme/widgets" {
		t.Errorf("unexpected repositories %+v", repos)
	}
	if n := len(e.tasks(t, queue.TaskSyncInstallation)); n != 1 {
		t.Errorf("want one sync task, got %d", n)
	}

	d := e.deliver(t, "pull_request", fixture(t, "pull_request_opened.json"))
	if d.Status != models.DeliveryProcessed || d.ProcessedAt == nil {
		t.Errorf("unexpected delivery %+v", d)
	}

	var pr models.PullRequest
	must(t, e.db.First(&pr).Error)
	if pr.Number != 7 || pr.HeadSHA != shaA || pr.AuthorLogin != "octocat" || pr.AuthorAssociation != "MEMBER" ||
		pr.IsFork || pr.State != models.PullRequestOpen {
		t.Errorf("unexpected pull request %+v", pr)
	}

	runs := e.runs(t)
	if len(runs) != 1 || runs[0].Status != models.RunQueued || runs[0].Trigger != models.TriggerOpened || runs[0].HeadSHA != shaA {
		t.Fatalf("unexpected runs %+v", runs)
	}
	tasks := e.tasks(t, queue.TaskRunReview)
	if len(tasks) != 1 {
		t.Fatalf("want one review task, got %d", len(tasks))
	}
	var payload queue.RunReviewPayload
	must(t, json.Unmarshal(tasks[0].Payload, &payload))
	if payload.RunID != runs[0].ID {
		t.Errorf("task is for run %d, want %d", payload.RunID, runs[0].ID)
	}
}

func TestRepeatedTaskCreatesOneRun(t *testing.T) {
	e := newEnv(t)
	e.install(t)

	id := e.receive(t, "pull_request", fixture(t, "pull_request_opened.json"))
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := e.process(t, id); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	if runs := e.runs(t); len(runs) != 1 {
		t.Errorf("want one run, got %d", len(runs))
	}
	if n := len(e.tasks(t, queue.TaskRunReview)); n != 1 {
		t.Errorf("want one review task, got %d", n)
	}
}

func TestSynchronizeSupersedesEarlierRun(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.deliver(t, "pull_request", prEvent(t, "opened", shaA, t0, nil))
	e.deliver(t, "pull_request", prEvent(t, "synchronize", shaB, t0.Add(time.Minute), nil))

	runs := e.runs(t)
	if len(runs) != 2 || runs[0].Status != models.RunSuperseded || runs[1].Status != models.RunQueued ||
		runs[1].HeadSHA != shaB || runs[1].Trigger != models.TriggerSynchronize {
		t.Errorf("unexpected runs %+v", runs)
	}
}

func TestOlderEventIsIgnored(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.deliver(t, "pull_request", prEvent(t, "synchronize", shaB, t0.Add(time.Minute), nil))
	d := e.deliver(t, "pull_request", prEvent(t, "opened", shaA, t0, nil))

	if d.Status != models.DeliveryIgnored {
		t.Errorf("got %s, want ignored", d.Status)
	}
	var pr models.PullRequest
	must(t, e.db.First(&pr).Error)
	if pr.HeadSHA != shaB {
		t.Errorf("an older event overwrote the head commit: %s", pr.HeadSHA)
	}
	if runs := e.runs(t); len(runs) != 1 {
		t.Errorf("want one run, got %d", len(runs))
	}
}

func TestDraftIsReviewedWhenReady(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	draft := func(pr map[string]any) { pr["draft"] = true }

	d := e.deliver(t, "pull_request", prEvent(t, "opened", shaA, t0, draft))
	if d.Status != models.DeliveryProcessed || d.Error != "no review: pull request is a draft" {
		t.Errorf("unexpected delivery %s %q", d.Status, d.Error)
	}
	if runs := e.runs(t); len(runs) != 0 {
		t.Fatalf("a draft must not be reviewed, got %+v", runs)
	}

	e.deliver(t, "pull_request", prEvent(t, "ready_for_review", shaA, t0.Add(time.Minute), nil))
	runs := e.runs(t)
	if len(runs) != 1 || runs[0].Trigger != models.TriggerReadyForReview {
		t.Errorf("unexpected runs %+v", runs)
	}
}

func TestClosingSupersedesActiveRun(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.deliver(t, "pull_request", prEvent(t, "opened", shaA, t0, nil))
	e.deliver(t, "pull_request", prEvent(t, "closed", shaA, t0.Add(time.Minute), func(pr map[string]any) {
		pr["state"] = "closed"
		pr["merged"] = true
	}))

	runs := e.runs(t)
	if len(runs) != 1 || runs[0].Status != models.RunSuperseded || runs[0].StatusReason != "pull request closed" {
		t.Errorf("unexpected runs %+v", runs)
	}
	var pr models.PullRequest
	must(t, e.db.First(&pr).Error)
	if pr.State != models.PullRequestMerged {
		t.Errorf("got state %s, want merged", pr.State)
	}

	// Reopening reviews again.
	e.deliver(t, "pull_request", prEvent(t, "reopened", shaA, t0.Add(2*time.Minute), nil))
	if runs := e.runs(t); len(runs) != 2 || runs[1].Status != models.RunQueued {
		t.Errorf("unexpected runs after reopen %+v", runs)
	}
}

func TestSuspendedInstallationIsNotReviewed(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.deliver(t, "installation", []byte(`{"action":"suspend","installation":{"id":777,"account":{"id":9001,"login":"acme","type":"Organization"}}}`))

	d := e.deliver(t, "pull_request", prEvent(t, "opened", shaA, t0, nil))
	if d.Error != "no review: installation is suspended" {
		t.Errorf("unexpected reason %q", d.Error)
	}
	if runs := e.runs(t); len(runs) != 0 {
		t.Errorf("want no runs, got %+v", runs)
	}

	e.deliver(t, "installation", []byte(`{"action":"unsuspend","installation":{"id":777,"account":{"id":9001,"login":"acme","type":"Organization"}}}`))
	e.deliver(t, "pull_request", prEvent(t, "synchronize", shaB, t0.Add(time.Minute), nil))
	if runs := e.runs(t); len(runs) != 1 {
		t.Errorf("want one run after unsuspend, got %+v", runs)
	}
}

func TestRemovedRepositoryIsNotReviewed(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.deliver(t, "installation_repositories", []byte(`{"action":"removed",
		"installation":{"id":777,"account":{"id":9001,"login":"acme","type":"Organization"}},
		"repositories_removed":[{"id":5001,"name":"widgets","full_name":"acme/widgets"}]}`))

	d := e.deliver(t, "pull_request", prEvent(t, "opened", shaA, t0, nil))
	if d.Error != "no review: repository access was removed" {
		t.Errorf("unexpected reason %q", d.Error)
	}
}

func TestUnknownInstallationIsFetched(t *testing.T) {
	e := newEnv(t)

	d := e.deliver(t, "pull_request", fixture(t, "pull_request_opened.json"))
	if d.Status != models.DeliveryProcessed {
		t.Fatalf("unexpected delivery %s %q", d.Status, d.Error)
	}
	in, err := e.store.InstallationByGitHubID(t.Context(), installID)
	must(t, err)
	if in.AccountLogin != "acme" {
		t.Errorf("unexpected installation %+v", in)
	}
	repo, err := e.store.RepositoryByGitHubID(t.Context(), repository.InstallationScope(in.ID), repoID)
	must(t, err)
	if repo.DefaultBranch != "main" {
		t.Errorf("unexpected repository %+v", repo)
	}
	if n := len(e.runs(t)); n != 1 {
		t.Errorf("want one run, got %d", n)
	}
	if n := len(e.tasks(t, queue.TaskSyncInstallation)); n != 1 {
		t.Errorf("want one sync task, got %d", n)
	}
}

func TestUninstalledBeforeProcessingIsIgnored(t *testing.T) {
	e := newEnv(t)
	e.gh.set(func(f *fakeGitHub) { f.gone = true })

	d := e.deliver(t, "pull_request", fixture(t, "pull_request_opened.json"))
	if d.Status != models.DeliveryIgnored {
		t.Errorf("got %s %q, want ignored", d.Status, d.Error)
	}
}

func TestMalformedPayloadFailsTheDelivery(t *testing.T) {
	e := newEnv(t)
	e.install(t)

	for _, payload := range []string{`{"action":"opened","installation":{"id":777}}`, `{"action":"opened","installation":"x"}`} {
		d := e.deliver(t, "pull_request", []byte(payload))
		if d.Status != models.DeliveryFailed || d.Error == "" {
			t.Errorf("%s: got %s %q, want failed", payload, d.Status, d.Error)
		}
	}
}

func TestUnhandledEventIsIgnored(t *testing.T) {
	e := newEnv(t)
	if d := e.deliver(t, "ping", []byte(`{"zen":"Keep it simple."}`)); d.Status != models.DeliveryIgnored {
		t.Errorf("got %s, want ignored", d.Status)
	}
}

func TestCheckSuiteRequestedIsIgnored(t *testing.T) {
	e := newEnv(t)
	d := e.deliver(t, "check_suite", []byte(`{"action":"requested"}`))
	if d.Status != models.DeliveryIgnored || d.Error != "event not handled" {
		t.Errorf("got %s %q, want an intentionally ignored event", d.Status, d.Error)
	}
}

func TestSyncInstallationReconcilesRepositories(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.deliver(t, "installation_repositories", []byte(`{"action":"added",
		"installation":{"id":777,"account":{"id":9001,"login":"acme","type":"Organization"}},
		"repositories_added":[{"id":5002,"name":"old","full_name":"acme/old"}]}`))

	e.gh.set(func(f *fakeGitHub) {
		f.repos = []github.Repository{
			{ID: repoID, Name: "widgets", FullName: "acme/widgets", Private: true, DefaultBranch: "main"},
			{ID: 5003, Name: "new", FullName: "acme/new", DefaultBranch: "trunk"},
		}
	})
	raw, _ := json.Marshal(queue.SyncInstallationPayload{InstallationGitHubID: installID})
	must(t, e.p.SyncInstallation(t.Context(), raw))

	in, err := e.store.InstallationByGitHubID(t.Context(), installID)
	must(t, err)
	repos, err := e.store.Repositories(t.Context(), repository.InstallationScope(in.ID))
	must(t, err)
	got := map[string]string{}
	for _, r := range repos {
		got[r.FullName] = r.DefaultBranch
	}
	if len(got) != 2 || got["acme/widgets"] != "main" || got["acme/new"] != "trunk" {
		t.Errorf("unexpected repositories %v", got)
	}

	// GitHub says the installation is gone.
	e.gh.set(func(f *fakeGitHub) { f.gone = true })
	must(t, e.p.SyncInstallation(t.Context(), raw))
	in, err = e.store.InstallationByGitHubID(t.Context(), installID)
	must(t, err)
	if in.Status != models.InstallationDeleted {
		t.Errorf("got %s, want deleted", in.Status)
	}
}

func TestSyncMarksSuspension(t *testing.T) {
	e := newEnv(t)
	e.install(t)
	e.gh.set(func(f *fakeGitHub) { f.suspended = true })

	raw, _ := json.Marshal(queue.SyncInstallationPayload{InstallationGitHubID: installID})
	must(t, e.p.SyncInstallation(t.Context(), raw))
	in, err := e.store.InstallationByGitHubID(t.Context(), installID)
	must(t, err)
	if in.Status != models.InstallationSuspended {
		t.Errorf("got %s, want suspended", in.Status)
	}
}
