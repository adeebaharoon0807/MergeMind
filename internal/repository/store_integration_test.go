//go:build integration

package repository_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/database"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func newStore(t *testing.T) (*repository.Store, *gorm.DB) {
	t.Helper()
	db := testutil.OpenDB(t, testutil.DatabaseURL(t))
	return repository.New(db), db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type tenant struct {
	installation models.Installation
	repo         models.Repository
	pr           models.PullRequest
}

func newPR(repoID int64) models.PullRequest {
	return models.PullRequest{
		RepositoryID: repoID, Number: 1, Title: "Change", AuthorLogin: "dev", HeadSHA: "aaa", BaseSHA: "bbb",
		BaseRef: "main", State: models.PullRequestOpen, GitHubUpdatedAt: time.Now().UTC().Truncate(time.Second),
	}
}

func newTenant(t *testing.T, s *repository.Store, n int64) tenant {
	t.Helper()
	ctx := t.Context()
	tn := tenant{installation: models.Installation{
		GitHubID: n, AccountID: n, AccountLogin: fmt.Sprintf("org%d", n), AccountType: "Organization",
	}}
	must(t, s.UpsertInstallation(ctx, &tn.installation))
	tn.repo = models.Repository{
		InstallationID: tn.installation.ID, GitHubID: n * 100, Name: "repo",
		FullName: fmt.Sprintf("org%d/repo", n), Private: true, DefaultBranch: "main",
	}
	must(t, s.UpsertRepository(ctx, &tn.repo))
	tn.pr = newPR(tn.repo.ID)
	applied, err := s.UpsertPullRequest(ctx, &tn.pr)
	must(t, err)
	if !applied {
		t.Fatal("first pull request event must apply")
	}
	return tn
}

func TestMigrationsRollBackAndReapply(t *testing.T) {
	m, err := database.NewMigrator(testutil.DatabaseURL(t))
	must(t, err)
	must(t, m.Down())
	must(t, m.Up())
}

func TestModelsMatchSchema(t *testing.T) {
	_, db := newStore(t)
	all := []any{
		&models.Installation{}, &models.Repository{}, &models.PullRequest{}, &models.ReviewRun{}, &models.Finding{},
		&models.LLMCall{}, &models.UsagePeriod{}, &models.WebhookDelivery{}, &models.OutboxMessage{},
		&models.User{}, &models.AuditEvent{},
	}
	for _, model := range all {
		s, err := schema.Parse(model, &sync.Map{}, schema.NamingStrategy{})
		must(t, err)
		columns, err := db.Migrator().ColumnTypes(model)
		must(t, err)

		inTable := map[string]bool{}
		for _, c := range columns {
			inTable[c.Name()] = true
			if s.LookUpField(c.Name()) == nil {
				t.Errorf("%s: column %s has no model field", s.Table, c.Name())
			}
		}
		for _, name := range s.DBNames {
			if !inTable[name] {
				t.Errorf("%s: field column %s does not exist", s.Table, name)
			}
		}
	}
}

func TestUpsertKeepsTenantSettings(t *testing.T) {
	s, db := newStore(t)
	tn := newTenant(t, s, 1)
	must(t, db.Model(&tn.repo).Updates(map[string]any{"enabled": false, "settings": `{"a":1}`}).Error)

	again := models.Repository{InstallationID: tn.installation.ID, GitHubID: tn.repo.GitHubID, Name: "renamed", FullName: "org1/renamed"}
	must(t, s.UpsertRepository(t.Context(), &again))
	if again.ID != tn.repo.ID || again.Enabled || string(again.Settings) != `{"a": 1}` || again.Name != "renamed" {
		t.Errorf("unexpected row: %+v settings=%s", again, again.Settings)
	}
}

func TestRemovedRepositoryIsHiddenUntilReadded(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	a, b := newTenant(t, s, 1), newTenant(t, s, 2)
	scope := repository.InstallationScope(a.installation.ID)

	// One tenant cannot remove another's repository.
	must(t, s.MarkRepositoriesRemoved(ctx, b.installation.ID, []int64{a.repo.GitHubID}))
	_, err := s.Repository(ctx, scope, a.repo.ID)
	must(t, err)

	must(t, s.MarkRepositoriesRemoved(ctx, a.installation.ID, []int64{a.repo.GitHubID}))
	if _, err := s.Repository(ctx, scope, a.repo.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}

	again := models.Repository{InstallationID: a.installation.ID, GitHubID: a.repo.GitHubID, Name: "repo", FullName: "org1/repo"}
	must(t, s.UpsertRepository(ctx, &again))
	_, err = s.Repository(ctx, scope, a.repo.ID)
	must(t, err)
}

func TestInstallationStatus(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)

	must(t, s.SetInstallationStatus(ctx, tn.installation.ID, models.InstallationSuspended))
	got, err := s.InstallationByGitHubID(ctx, 1)
	must(t, err)
	if got.Status != models.InstallationSuspended || got.SuspendedAt == nil {
		t.Errorf("unexpected: %+v", got)
	}
	must(t, s.SetInstallationStatus(ctx, tn.installation.ID, models.InstallationActive))
	got, err = s.InstallationByGitHubID(ctx, 1)
	must(t, err)
	if got.SuspendedAt != nil {
		t.Error("suspended_at must be cleared")
	}
	if err := s.SetInstallationStatus(ctx, 999, models.InstallationActive); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestTenantIsolation(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	a, b := newTenant(t, s, 1), newTenant(t, s, 2)

	run := models.ReviewRun{PullRequestID: a.pr.ID, HeadSHA: "aaa", Trigger: models.TriggerOpened}
	_, err := s.CreateRun(ctx, repository.InstallationScope(a.installation.ID), &run)
	must(t, err)

	allowed := map[string]repository.Scope{
		"tenant":     repository.InstallationScope(a.installation.ID),
		"repository": repository.RepositoryScope(a.installation.ID, a.repo.ID),
	}
	for name, scope := range allowed {
		t.Run("allowed/"+name, func(t *testing.T) {
			_, err := s.Repository(ctx, scope, a.repo.ID)
			must(t, err)
			_, err = s.PullRequest(ctx, scope, a.pr.ID)
			must(t, err)
			got, err := s.Run(ctx, scope, run.ID)
			must(t, err)
			if got.ID != run.ID || got.PullRequestID != a.pr.ID || got.Status != models.RunQueued {
				t.Errorf("joined columns leaked into the result: %+v", got)
			}
			runs, err := s.Runs(ctx, scope, a.repo.ID, 0, 10)
			must(t, err)
			repos, err := s.Repositories(ctx, scope)
			must(t, err)
			if len(runs) != 1 || len(repos) != 1 {
				t.Errorf("got %d runs and %d repositories", len(runs), len(repos))
			}
		})
	}

	denied := map[string]repository.Scope{
		"zero value":          {},
		"other tenant":        repository.InstallationScope(b.installation.ID),
		"no repositories":     repository.RepositoryScope(a.installation.ID),
		"other repository":    repository.RepositoryScope(a.installation.ID, b.repo.ID),
		"mismatched tenant":   repository.RepositoryScope(b.installation.ID, a.repo.ID),
		"nonexistent tenants": repository.InstallationScope(-1),
	}
	for name, scope := range denied {
		t.Run("denied/"+name, func(t *testing.T) {
			_, repoErr := s.Repository(ctx, scope, a.repo.ID)
			_, prErr := s.PullRequest(ctx, scope, a.pr.ID)
			_, runErr := s.Run(ctx, scope, run.ID)
			_, createErr := s.CreateRun(ctx, scope, &models.ReviewRun{PullRequestID: a.pr.ID, HeadSHA: "x", Trigger: models.TriggerAPI})
			for what, err := range map[string]error{"repository": repoErr, "pull request": prErr, "run": runErr, "create": createErr} {
				if !errors.Is(err, repository.ErrNotFound) {
					t.Errorf("%s: got %v, want ErrNotFound", what, err)
				}
			}
			runs, err := s.Runs(ctx, scope, a.repo.ID, 0, 10)
			must(t, err)
			if len(runs) != 0 {
				t.Errorf("leaked %d runs", len(runs))
			}
			repos, err := s.Repositories(ctx, scope)
			must(t, err)
			for _, r := range repos {
				if r.ID == a.repo.ID {
					t.Error("leaked repository")
				}
			}
		})
	}
}

func TestOldPullRequestEventIsIgnored(t *testing.T) {
	s, _ := newStore(t)
	tn := newTenant(t, s, 1)

	newer := newPR(tn.repo.ID)
	newer.HeadSHA, newer.GitHubUpdatedAt = "new", tn.pr.GitHubUpdatedAt.Add(time.Minute)
	applied, err := s.UpsertPullRequest(t.Context(), &newer)
	must(t, err)
	if !applied || newer.ID != tn.pr.ID {
		t.Errorf("newer event must update the same row: %+v", newer)
	}

	older := newPR(tn.repo.ID)
	older.HeadSHA, older.GitHubUpdatedAt = "old", tn.pr.GitHubUpdatedAt.Add(-time.Minute)
	applied, err = s.UpsertPullRequest(t.Context(), &older)
	must(t, err)
	if applied || older.HeadSHA != "new" || older.ID != tn.pr.ID {
		t.Errorf("older event must be ignored: applied=%t %+v", applied, older)
	}
}

func TestConcurrentRunsLeaveOneActive(t *testing.T) {
	s, db := newStore(t)
	tn := newTenant(t, s, 1)
	scope := repository.InstallationScope(tn.installation.ID)

	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.CreateRun(context.Background(), scope,
				&models.ReviewRun{PullRequestID: tn.pr.ID, HeadSHA: "aaa", Trigger: models.TriggerSynchronize})
		}()
	}
	wg.Wait()
	for _, err := range errs {
		must(t, err)
	}

	var active, superseded int64
	must(t, db.Model(&models.ReviewRun{}).Where("status IN ?", models.ActiveRunStatuses).Count(&active).Error)
	must(t, db.Model(&models.ReviewRun{}).Where("status = ? AND finished_at IS NOT NULL", models.RunSuperseded).Count(&superseded).Error)
	if active != 1 || superseded != n-1 {
		t.Errorf("got %d active and %d superseded, want 1 and %d", active, superseded, n-1)
	}

	// The database rejects a second active run even if code forgets to check.
	err := db.Create(&models.ReviewRun{PullRequestID: tn.pr.ID, HeadSHA: "x", Trigger: models.TriggerAPI, Status: models.RunRunning}).Error
	if err == nil {
		t.Error("the database must reject a second active run")
	}
}

func TestSupersededRunCannotContinue(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)
	scope := repository.InstallationScope(tn.installation.ID)

	first := models.ReviewRun{PullRequestID: tn.pr.ID, HeadSHA: "aaa", Trigger: models.TriggerOpened}
	_, err := s.CreateRun(ctx, scope, &first)
	must(t, err)
	must(t, s.TransitionRun(ctx, first.ID, models.RunQueued, models.RunRunning, ""))

	second := models.ReviewRun{PullRequestID: tn.pr.ID, HeadSHA: "bbb", Trigger: models.TriggerSynchronize}
	ids, err := s.CreateRun(ctx, scope, &second)
	must(t, err)
	if len(ids) != 1 || ids[0] != first.ID {
		t.Errorf("superseded %v, want [%d]", ids, first.ID)
	}
	if err := s.TransitionRun(ctx, first.ID, models.RunRunning, models.RunPublishing, ""); !errors.Is(err, repository.ErrConflict) {
		t.Errorf("got %v, want ErrConflict", err)
	}
	if err := s.TransitionRun(ctx, second.ID, models.RunQueued, models.RunCompleted, ""); err == nil || errors.Is(err, repository.ErrConflict) {
		t.Errorf("an invalid transition must be refused, got %v", err)
	}
}

func TestRunsPagination(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)
	scope := repository.InstallationScope(tn.installation.ID)
	for range 5 {
		_, err := s.CreateRun(ctx, scope, &models.ReviewRun{PullRequestID: tn.pr.ID, HeadSHA: "aaa", Trigger: models.TriggerAPI})
		must(t, err)
	}

	var seen []int64
	var before int64
	for {
		page, err := s.Runs(ctx, scope, tn.repo.ID, before, 2)
		must(t, err)
		if len(page) == 0 {
			break
		}
		for _, r := range page {
			seen = append(seen, r.ID)
		}
		before = page[len(page)-1].ID
	}
	if len(seen) != 5 {
		t.Errorf("got %v", seen)
	}
	if _, err := s.Runs(ctx, scope, tn.repo.ID, 0, 1000); err == nil {
		t.Error("an unbounded page must be refused")
	}
}

func TestDuplicateDelivery(t *testing.T) {
	s, _ := newStore(t)
	for i, want := range []bool{true, false} {
		// GitHub text can contain an escaped NUL, which JSONB would reject.
		d := models.WebhookDelivery{DeliveryID: "abc", Event: "pull_request", Payload: json.RawMessage(`{"title":"a\u0000b"}`)}
		created, err := s.InsertDelivery(t.Context(), &d)
		must(t, err)
		if created != want {
			t.Errorf("attempt %d: created=%t, want %t", i, created, want)
		}
	}
}

func TestOutboxFollowsTransaction(t *testing.T) {
	s, db := newStore(t)
	err := s.Transaction(t.Context(), func(tx *repository.Store) error {
		if _, err := tx.InsertOutbox(t.Context(), "webhook:process", json.RawMessage(`{}`), 0); err != nil {
			return err
		}
		return errors.New("rollback")
	})
	if err == nil {
		t.Fatal("expected the error back")
	}
	var count int64
	must(t, db.Model(&models.OutboxMessage{}).Count(&count).Error)
	if count != 0 {
		t.Error("a rolled back change must not leave a task")
	}
}

func TestConcurrentDispatchSendsOnce(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	for range 200 {
		_, err := s.InsertOutbox(ctx, "webhook:process", json.RawMessage(`{}`), 0)
		must(t, err)
	}
	delayed, err := s.InsertOutbox(ctx, "webhook:process", json.RawMessage(`{}`), time.Hour)
	must(t, err)

	var mu sync.Mutex
	counts := map[string]int{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				sent, err := s.DispatchOutbox(context.Background(), 10, func(m models.OutboxMessage) error {
					mu.Lock()
					defer mu.Unlock()
					counts[m.ID]++
					return nil
				})
				if err != nil {
					t.Error(err)
					return
				}
				if sent == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()

	// A relay may see nothing while others hold the rows, so finish the rest.
	_, err = s.DispatchOutbox(ctx, 1000, func(m models.OutboxMessage) error { counts[m.ID]++; return nil })
	must(t, err)

	if len(counts) != 200 || counts[delayed] != 0 {
		t.Errorf("sent %d messages (delayed sent %d times)", len(counts), counts[delayed])
	}
	for id, n := range counts {
		if n != 1 {
			t.Errorf("%s was sent %d times", id, n)
		}
	}
}

func TestDispatchKeepsSentRowsWhenOneFails(t *testing.T) {
	s, db := newStore(t)
	ctx := t.Context()
	for range 3 {
		_, err := s.InsertOutbox(ctx, "webhook:process", json.RawMessage(`{}`), 0)
		must(t, err)
	}

	calls := 0
	sent, err := s.DispatchOutbox(ctx, 10, func(models.OutboxMessage) error {
		calls++
		if calls == 2 {
			return errors.New("redis down")
		}
		return nil
	})
	if sent != 1 || err == nil || calls != 2 {
		t.Errorf("sent=%d calls=%d err=%v", sent, calls, err)
	}

	sent, err = s.DispatchOutbox(ctx, 10, func(models.OutboxMessage) error {
		return &repository.PermanentError{Err: errors.New("bad type")}
	})
	must(t, err)
	var failed int64
	must(t, db.Model(&models.OutboxMessage{}).Where("failed_at IS NOT NULL").Count(&failed).Error)
	if sent != 0 || failed != 2 {
		t.Errorf("sent=%d failed=%d, want 0 and 2", sent, failed)
	}
}

func TestPurgeKeepsFailedAndRecent(t *testing.T) {
	s, db := newStore(t)
	ctx := t.Context()
	var ids []string
	for range 3 {
		id, err := s.InsertOutbox(ctx, "webhook:process", json.RawMessage(`{}`), 0)
		must(t, err)
		ids = append(ids, id)
	}
	must(t, db.Exec("UPDATE outbox SET completed_at = NOW() - interval '8 days' WHERE id = ?", ids[0]).Error)
	must(t, s.CompleteOutbox(ctx, ids[1]))
	must(t, db.Exec("UPDATE outbox SET failed_at = NOW() - interval '30 days' WHERE id = ?", ids[2]).Error)

	deleted, err := s.PurgeOutbox(ctx, 7*24*time.Hour)
	must(t, err)
	if deleted != 1 {
		t.Errorf("deleted %d, want 1", deleted)
	}
}

func TestLockAndMarkDelivery(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	d := models.WebhookDelivery{DeliveryID: "d1", Event: "ping", Payload: json.RawMessage(`{}`)}
	_, err := s.InsertDelivery(ctx, &d)
	must(t, err)

	err = s.Transaction(ctx, func(tx *repository.Store) error {
		got, err := tx.LockDelivery(ctx, "d1")
		if err != nil {
			return err
		}
		if got.Status != models.DeliveryReceived || got.ProcessedAt != nil {
			t.Errorf("unexpected delivery %+v", got)
		}
		return tx.MarkDelivery(ctx, got.ID, models.DeliveryIgnored, "")
	})
	must(t, err)

	err = s.Transaction(ctx, func(tx *repository.Store) error {
		got, err := tx.LockDelivery(ctx, "d1")
		if err != nil {
			return err
		}
		if got.Status != models.DeliveryIgnored || got.ProcessedAt == nil {
			t.Errorf("unexpected delivery %+v", got)
		}
		return nil
	})
	must(t, err)

	if _, err := s.LockDelivery(ctx, "missing"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
	if err := s.MarkDelivery(ctx, 999, models.DeliveryFailed, "x"); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func TestRepositoryByGitHubID(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	a, b := newTenant(t, s, 1), newTenant(t, s, 2)

	got, err := s.RepositoryByGitHubID(ctx, repository.InstallationScope(a.installation.ID), a.repo.GitHubID)
	must(t, err)
	if got.ID != a.repo.ID {
		t.Errorf("got repository %d, want %d", got.ID, a.repo.ID)
	}
	if _, err := s.RepositoryByGitHubID(ctx, repository.InstallationScope(b.installation.ID), a.repo.GitHubID); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("another tenant's repository must be hidden, got %v", err)
	}

	must(t, s.MarkRepositoriesRemoved(ctx, a.installation.ID, []int64{a.repo.GitHubID}))
	got, err = s.RepositoryByGitHubID(ctx, repository.InstallationScope(a.installation.ID), a.repo.GitHubID)
	must(t, err)
	if got.RemovedAt == nil {
		t.Error("a removed repository must be returned with RemovedAt set")
	}
}

func TestSupersedeActiveRuns(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)
	scope := repository.InstallationScope(tn.installation.ID)

	run := models.ReviewRun{PullRequestID: tn.pr.ID, HeadSHA: "aaa", Trigger: models.TriggerOpened}
	_, err := s.CreateRun(ctx, scope, &run)
	must(t, err)

	ids, err := s.SupersedeActiveRuns(ctx, tn.pr.ID, "pull request closed")
	must(t, err)
	if len(ids) != 1 || ids[0] != run.ID {
		t.Errorf("superseded %v, want [%d]", ids, run.ID)
	}
	got, err := s.Run(ctx, scope, run.ID)
	must(t, err)
	if got.Status != models.RunSuperseded || got.StatusReason != "pull request closed" || got.FinishedAt == nil {
		t.Errorf("unexpected run %+v", got)
	}

	ids, err = s.SupersedeActiveRuns(ctx, tn.pr.ID, "again")
	must(t, err)
	if len(ids) != 0 {
		t.Errorf("finished runs must not be superseded again, got %v", ids)
	}
}

func startedRun(t *testing.T, s *repository.Store, tn tenant) models.ReviewRun {
	t.Helper()
	run := models.ReviewRun{PullRequestID: tn.pr.ID, HeadSHA: "aaa", Trigger: models.TriggerOpened}
	_, err := s.CreateRun(t.Context(), repository.InstallationScope(tn.installation.ID), &run)
	must(t, err)
	must(t, s.StartRun(t.Context(), run.ID, time.Minute))
	return run
}

func TestConcurrentReservationsStayWithinLimit(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)

	// Each run needs its own pull request, as only one run per PR is active.
	const n = 10
	runs := make([]models.ReviewRun, n)
	for i := range n {
		pr := newPR(tn.repo.ID)
		pr.Number = i + 2
		_, err := s.UpsertPullRequest(ctx, &pr)
		must(t, err)
		runs[i] = startedRun(t, s, tenant{installation: tn.installation, pr: pr})
	}

	var wg sync.WaitGroup
	var granted sync.Map
	for _, run := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.ReserveBudget(context.Background(), tn.installation.ID, run.ID, 300, 1000)
			if err != nil {
				t.Error(err)
			}
			if ok {
				granted.Store(run.ID, true)
			}
		}()
	}
	wg.Wait()

	count := 0
	granted.Range(func(_, _ any) bool { count++; return true })
	if count != 3 {
		t.Errorf("granted %d reservations of 300 within 1000, want 3", count)
	}
	p, err := s.UsagePeriod(ctx, tn.installation.ID, time.Now())
	must(t, err)
	if p.ReservedMicroUSD != 900 || p.LimitMicroUSD != 1000 {
		t.Errorf("unexpected period %+v", p)
	}
}

func TestSettleRunTurnsReservationIntoSpend(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)
	run := startedRun(t, s, tn)
	scope := repository.InstallationScope(tn.installation.ID)

	ok, err := s.ReserveBudget(ctx, tn.installation.ID, run.ID, 500, 1000)
	must(t, err)
	if !ok {
		t.Fatal("reservation refused")
	}
	// A retry keeps the existing reservation instead of adding another.
	ok, err = s.ReserveBudget(ctx, tn.installation.ID, run.ID, 500, 1000)
	must(t, err)
	if !ok {
		t.Fatal("a retried reservation must be kept")
	}

	for _, cost := range []int64{120, 30} {
		must(t, s.InsertLLMCall(ctx, &models.LLMCall{RunID: run.ID, Stage: "review", Model: "m",
			InputTokens: 10, CacheReadTokens: 5, OutputTokens: 2, CostMicroUSD: cost}))
	}
	for range 2 {
		must(t, s.SettleRun(ctx, run.ID))
	}

	p, err := s.UsagePeriod(ctx, tn.installation.ID, time.Now())
	must(t, err)
	if p.ReservedMicroUSD != 0 || p.SpentMicroUSD != 150 || p.RunCount != 1 {
		t.Errorf("unexpected period after settling twice %+v", p)
	}
	got, err := s.Run(ctx, scope, run.ID)
	must(t, err)
	if got.CostMicroUSD != 150 || got.InputTokens != 30 || got.OutputTokens != 4 || got.ReservedMicroUSD != 0 {
		t.Errorf("unexpected run totals %+v", got)
	}
}

func TestStartRunLease(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)
	run := startedRun(t, s, tn)

	if err := s.StartRun(ctx, run.ID, time.Minute); !errors.Is(err, repository.ErrConflict) {
		t.Errorf("a run with a live lease must not be claimed again, got %v", err)
	}
	must(t, s.ReleaseLease(ctx, run.ID))
	must(t, s.StartRun(ctx, run.ID, time.Minute))

	got, err := s.Run(ctx, repository.InstallationScope(tn.installation.ID), run.ID)
	must(t, err)
	if got.Attempt != 2 || got.Status != models.RunRunning {
		t.Errorf("unexpected run %+v", got)
	}

	_, err = s.SupersedeActiveRuns(ctx, tn.pr.ID, "closed")
	must(t, err)
	if err := s.ExtendLease(ctx, run.ID, time.Minute); !errors.Is(err, repository.ErrConflict) {
		t.Errorf("a superseded run's lease must not be extended, got %v", err)
	}
}

func TestPublishingRecords(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)
	run := startedRun(t, s, tn)

	must(t, s.ReplaceFindings(ctx, run.ID, []models.Finding{
		{Path: "a.go", StartLine: 1, EndLine: 1, Category: "bug", Severity: "high", Confidence: 0.9, Title: "a", Body: "b", Fingerprint: "fp-a", Status: models.FindingCandidate},
		{Path: "a.go", StartLine: 2, EndLine: 2, Category: "bug", Severity: "low", Confidence: 0.9, Title: "b", Body: "b", Fingerprint: "fp-b", Status: models.FindingCandidate},
		{Path: "a.go", StartLine: 3, EndLine: 3, Category: "bug", Severity: "low", Confidence: 0.9, Title: "c", Body: "b", Fingerprint: "fp-c", Status: models.FindingRejected},
	}))
	findings, err := s.Findings(ctx, run.ID)
	must(t, err)
	if len(findings) != 3 {
		t.Fatalf("want 3 findings, got %d", len(findings))
	}

	must(t, s.MarkFindingsPublished(ctx, run.ID, map[int64]int64{findings[0].ID: 1001}))
	must(t, s.MoveFindingsToSummary(ctx, run.ID))
	findings, err = s.Findings(ctx, run.ID)
	must(t, err)
	if findings[0].Status != models.FindingPublished || *findings[0].GitHubCommentID != 1001 ||
		findings[1].Status != models.FindingSummaryOnly || findings[2].Status != models.FindingRejected {
		t.Errorf("unexpected findings %+v", findings)
	}

	got, err := s.FindingByCommentID(ctx, tn.pr.ID, 1001)
	must(t, err)
	if got.ID != findings[0].ID {
		t.Errorf("found finding %d, want %d", got.ID, findings[0].ID)
	}
	if _, err := s.FindingByCommentID(ctx, tn.pr.ID, 9999); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}

	must(t, s.SetFindingStatus(ctx, findings[1].ID, models.FindingResolved))
	known, err := s.KnownFingerprints(ctx, tn.pr.ID)
	must(t, err)
	if len(known) != 2 || !known["fp-a"] || !known["fp-b"] {
		t.Errorf("published and resolved fingerprints must be known, got %v", known)
	}

	must(t, s.SetGitHubReviewID(ctx, run.ID, 77))
	must(t, s.SetCheckRunID(ctx, run.ID, 88))
	must(t, s.SetLastReviewedSHA(ctx, tn.pr.ID, "aaa"))
	scope := repository.InstallationScope(tn.installation.ID)
	r, err := s.Run(ctx, scope, run.ID)
	must(t, err)
	pr, err := s.PullRequestByNumber(ctx, scope, tn.repo.ID, tn.pr.Number)
	must(t, err)
	if *r.GitHubReviewID != 77 || *r.CheckRunID != 88 || pr.LastReviewedSHA == nil || *pr.LastReviewedSHA != "aaa" {
		t.Errorf("unexpected run %+v or pull request %+v", r, pr)
	}
	if _, err := s.PullRequestByNumber(ctx, repository.InstallationScope(999), tn.repo.ID, tn.pr.Number); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("another tenant must not see the pull request, got %v", err)
	}
}

func TestUsersAndAudit(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	tn := newTenant(t, s, 1)

	u := models.User{GitHubID: 42, Login: "octo"}
	must(t, s.UpsertUser(ctx, &u))
	again := models.User{GitHubID: 42, Login: "octo-renamed", AvatarURL: "https://a"}
	must(t, s.UpsertUser(ctx, &again))
	if again.ID != u.ID || again.Login != "octo-renamed" {
		t.Errorf("a login must update the same user: %+v vs %+v", u, again)
	}

	must(t, s.InsertAudit(ctx, &models.AuditEvent{InstallationID: tn.installation.ID, UserID: &u.ID,
		Action: models.AuditRepositoryUpdated, TargetID: tn.repo.ID, Details: json.RawMessage(`{"enabled":false}`)}))
	events, err := s.AuditEvents(ctx, tn.installation.ID, 10)
	must(t, err)
	if len(events) != 1 || events[0].Action != models.AuditRepositoryUpdated || *events[0].UserID != u.ID {
		t.Errorf("unexpected audit events %+v", events)
	}
}

func TestDashboardQueries(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	a, b := newTenant(t, s, 1), newTenant(t, s, 2)
	must(t, s.SetInstallationStatus(ctx, b.installation.ID, models.InstallationDeleted))

	ins, err := s.InstallationsByGitHubIDs(ctx, []int64{1, 2, 3})
	must(t, err)
	if len(ins) != 1 || ins[0].ID != a.installation.ID {
		t.Errorf("deleted and unknown installations must be left out, got %+v", ins)
	}
	repos, err := s.RepositoriesByGitHubIDs(ctx, a.installation.ID, []int64{a.repo.GitHubID, b.repo.GitHubID})
	must(t, err)
	if len(repos) != 1 || repos[0].ID != a.repo.ID {
		t.Errorf("another tenant's repository must be left out, got %+v", repos)
	}

	scope := repository.RepositoryScope(a.installation.ID, a.repo.ID)
	off := false
	must(t, s.UpdateRepository(ctx, scope, a.repo.ID, &off, json.RawMessage(`{"max_comments":3}`)))
	got, err := s.Repository(ctx, scope, a.repo.ID)
	must(t, err)
	if got.Enabled || string(got.Settings) != `{"max_comments": 3}` {
		t.Errorf("unexpected repository %+v settings %s", got, got.Settings)
	}
	if err := s.UpdateRepository(ctx, repository.RepositoryScope(a.installation.ID), a.repo.ID, &off, nil); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("an out-of-scope update must be refused, got %v", err)
	}

	for range 2 {
		_, err := s.CreateRun(ctx, scope, &models.ReviewRun{PullRequestID: a.pr.ID, HeadSHA: "aaa", Trigger: models.TriggerAPI})
		must(t, err)
	}
	latest, err := s.LatestRuns(ctx, scope, []int64{a.repo.ID})
	must(t, err)
	runs, err := s.Runs(ctx, scope, a.repo.ID, 0, 1)
	must(t, err)
	if latest[a.repo.ID].ID != runs[0].ID {
		t.Errorf("latest run %d, want %d", latest[a.repo.ID].ID, runs[0].ID)
	}

	ok, err := s.ReserveBudget(ctx, a.installation.ID, runs[0].ID, 10, 1000)
	must(t, err)
	if !ok {
		t.Fatal("reservation refused")
	}
	periods, err := s.UsagePeriods(ctx, a.installation.ID, 6)
	must(t, err)
	if len(periods) != 1 || periods[0].LimitMicroUSD != 1000 {
		t.Errorf("unexpected periods %+v", periods)
	}
}
