package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"golang.org/x/sync/errgroup"
)

const (
	// Longer than the review:run task timeout, so a live attempt never loses
	// its lease. A crashed attempt's run can be claimed after this.
	runLease = 35 * time.Minute
	// An attempt stops this long before its task times out, so that it can
	// still hand the rest of the review to another attempt.
	attemptMargin = time.Minute
	// File contents fetched at once.
	contentParallelism = 5
	// GitHub's compare API lists at most 300 files.
	maxCompareFiles = 300
)

// errSuperseded means the run stopped being ours: a newer push or a closed
// pull request superseded it.
var errSuperseded = errors.New("review run was superseded")

var errNoApp = errors.New("GitHub App credentials are not configured")

// GitHubApp is what the runner needs from internal/github.
type GitHubApp interface {
	Installation(installationID int64) *github.Client
}

type RunnerConfig struct {
	// MonthlyBudgetMicroUSD is the limit for a tenant's new month.
	MonthlyBudgetMicroUSD int64
	MaxDiffTokens         int
}

// Runner handles review:run tasks.
type Runner struct {
	store  *repository.Store
	app    GitHubApp
	engine *Engine
	log    *slog.Logger
	cfg    RunnerConfig
}

// NewRunner returns a runner. A nil app fails every run, for development
// setups without GitHub credentials.
func NewRunner(store *repository.Store, app GitHubApp, engine *Engine, log *slog.Logger, cfg RunnerConfig) *Runner {
	return &Runner{store: store, app: app, engine: engine, log: log, cfg: cfg}
}

func (r *Runner) Handle(ctx context.Context, payload []byte) error {
	var task queue.RunReviewPayload
	if err := queue.DecodePayload(payload, &task); err != nil {
		return err
	}

	rc, err := r.store.ReviewContext(ctx, task.RunID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if rc.Run.Status != models.RunQueued && rc.Run.Status != models.RunRunning {
		return nil
	}

	if err := r.store.StartRun(ctx, rc.Run.ID, runLease); errors.Is(err, repository.ErrConflict) {
		return r.claimConflict(ctx, rc.Run.ID)
	} else if err != nil {
		return err
	}

	log := r.log.With("run_id", rc.Run.ID, "repository", rc.Repository.FullName, "pull_request", rc.PullRequest.Number)
	workCtx, cancel := ctx, context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		workCtx, cancel = context.WithDeadline(ctx, deadline.Add(-attemptMargin))
	}
	defer cancel()
	var answered atomic.Int64
	err = r.review(workCtx, rc, log, &answered)
	if err == nil {
		return nil
	}

	if errors.Is(err, errSuperseded) {
		log.Info("review stopped: superseded")
		return r.settle(ctx, rc.Run.ID)
	}

	// Let the next attempt start at once instead of waiting out the lease.
	if releaseErr := r.store.ReleaseLease(context.WithoutCancel(ctx), rc.Run.ID); releaseErr != nil {
		log.Warn("could not release the run lease", "error", releaseErr)
	}

	if retry := asRetryAfter(err); retry != nil {
		return retry
	}
	// Each such attempt finishes some of a limited number of requests, so this
	// cannot go on forever.
	if ctx.Err() == nil && errors.Is(workCtx.Err(), context.DeadlineExceeded) && answered.Load() > 0 {
		log.Info("review needs more time and will continue", "requests_finished", answered.Load())
		return &queue.RetryAfterError{After: time.Second, PreserveOutboxAge: true, Err: errors.New("review continues in another attempt")}
	}

	if permanent(err) || queue.IsLastAttempt(ctx) {
		return r.failRun(context.WithoutCancel(ctx), rc.Run.ID, failureReason(err))
	}

	log.Warn("review attempt failed and will be retried", "error", err)
	return err
}

// claimConflict decides what to do when a run could not be claimed.
func (r *Runner) claimConflict(ctx context.Context, runID int64) error {
	rc, err := r.store.ReviewContext(ctx, runID)
	if err != nil {
		return err
	}
	run := rc.Run
	if run.Status == models.RunRunning && run.LeaseExpiresAt != nil {
		// Another attempt holds it. Try again when its lease ends.
		wait := time.Until(*run.LeaseExpiresAt) + time.Second
		return &queue.RetryAfterError{After: max(wait, time.Second), Err: errors.New("review run is held by another attempt")}
	}

	return nil
}

func (r *Runner) review(ctx context.Context, rc *repository.ReviewContext, log *slog.Logger, answered *atomic.Int64) error {
	if reason := notReviewable(rc); reason != "" {
		return r.finish(ctx, rc.Run.ID, models.RunSkipped, reason)
	}
	if r.app == nil {
		return queue.Permanent(errNoApp)
	}

	repo := rc.Repository.FullName
	gh := r.app.Installation(rc.Installation.GitHubID)
	r.ensureCheck(ctx, gh, rc, log)

	detail, err := gh.GetPullRequest(ctx, repo, rc.PullRequest.Number)
	if err != nil {
		return fmt.Errorf("get pull request: %w", err)
	}
	switch {
	case detail.State != "open":
		return r.finish(ctx, rc.Run.ID, models.RunSkipped, "pull request is no longer open")
	case detail.Head.SHA != rc.Run.HeadSHA:
		// The webhook for the newer commit creates its own run.
		return r.finish(ctx, rc.Run.ID, models.RunSkipped, "pull request has newer commits")
	}

	mode, files, err := r.changedFiles(ctx, gh, rc)
	if err != nil {
		return err
	}

	fileSettings, configNote, err := loadRepoConfig(ctx, gh, repo, detail.Base.SHA)
	if err != nil {
		return err
	}
	settings, _ := EffectiveSettings(DecodeSettings(rc.Repository.Settings), fileSettings)
	selected, skipped := SelectFiles(files, settings)
	if len(selected) == 0 {
		return r.finish(ctx, rc.Run.ID, models.RunSkipped, "no reviewable changes")
	}
	if err := r.loadContent(ctx, gh, repo, rc.Run.HeadSHA, selected, log); err != nil {
		return err
	}
	info := PRInfo{
		RunID: rc.Run.ID, Repo: repo, Number: rc.PullRequest.Number, Title: detail.Title, Body: detail.Body,
		Author: detail.User.Login, BaseRef: detail.Base.Ref,
	}
	batches, over, err := r.engine.BuildBatches(selected, r.cfg.MaxDiffTokens, info, settings)
	if err != nil {
		return queue.Permanent(err)
	}
	skipped = append(skipped, over...)
	if len(batches) == 0 {
		log.Warn("no review files fit the request budget", "run_id", rc.Run.ID, "skipped_files", skipped)
		return r.finish(ctx, rc.Run.ID, models.RunSkipped, "no changes fit within the configured review request-token budget")
	}

	estimate, err := r.engine.EstimateMicroForReview(batches, info, settings)
	if err != nil {
		return queue.Permanent(err)
	}
	ok, err := r.store.ReserveBudget(ctx, rc.Installation.ID, rc.Run.ID, estimate, r.cfg.MonthlyBudgetMicroUSD)
	if err != nil {
		return err
	}
	if !ok {
		return r.finish(ctx, rc.Run.ID, models.RunSkipped, "the monthly AI review budget has been reached")
	}

	prior, err := r.store.KnownFingerprints(ctx, rc.PullRequest.ID)
	if err != nil {
		return err
	}

	log.Info("review started", "mode", mode, "files", len(selected), "batches", len(batches),
		"skipped_files", len(skipped), "reserved_micro_usd", estimate)

	result, err := r.engine.Run(ctx, info, settings, batches, prior, r.recorder(rc.Run.ID, answered))
	if err != nil {
		return err
	}
	if configNote != "" {
		result.Notes = append(result.Notes, configNote)
	}
	result.Partial = result.Partial || requiresPartialStatus(skipped)

	err = r.store.Transaction(ctx, func(tx *repository.Store) error {
		reason := ""
		if result.Partial {
			reason = partialReviewStatusReason
		}
		err := tx.TransitionRun(ctx, rc.Run.ID, models.RunRunning, models.RunPublishing, reason)
		if errors.Is(err, repository.ErrConflict) {
			return errSuperseded
		}
		if err != nil {
			return err
		}
		if err := tx.ReplaceFindings(ctx, rc.Run.ID, result.Findings); err != nil {
			return err
		}
		err = tx.SaveRunResult(ctx, rc.Run.ID, repository.RunResult{
			Mode: mode, Model: r.engine.cfg.ReviewModel, PromptVersion: PromptVersion,
			Summary: renderSummary(result, skipped),
		})
		if err != nil {
			return err
		}
		if err := tx.SettleRun(ctx, rc.Run.ID); err != nil {
			return err
		}
		_, err = queue.Enqueue(ctx, tx, queue.TaskPublishReview, queue.RunReviewPayload{RunID: rc.Run.ID}, 0)
		return err
	})
	if err != nil {
		return err
	}

	counts := map[string]int{}
	for _, f := range result.Findings {
		counts[f.Status]++
	}
	log.Info("review finished", "inline", counts[models.FindingCandidate], "summary_only", counts[models.FindingSummaryOnly],
		"rejected", counts[models.FindingRejected], "suppressed", counts[models.FindingSuppressed])

	return nil
}

func requiresPartialStatus(skipped []Skipped) bool {
	for _, file := range skipped {
		switch file.Reason {
		case "ignored by path rules", "no text diff":
			continue
		default:
			return true
		}
	}
	return false
}

// changedFiles returns only the commits since the last review when that is
// possible, and the whole pull request otherwise.
func (r *Runner) changedFiles(ctx context.Context, gh *github.Client, rc *repository.ReviewContext) (models.RunMode, []github.File, error) {
	repo := rc.Repository.FullName
	// Someone asking for a review wants the whole pull request looked at.
	last := rc.PullRequest.LastReviewedSHA
	if rc.Run.Trigger == models.TriggerComment {
		last = nil
	}
	if last != nil && *last != rc.Run.HeadSHA {
		cmp, err := gh.CompareCommits(ctx, repo, *last, rc.Run.HeadSHA)
		switch {
		case err == nil && cmp.Status == "ahead" && len(cmp.Files) < maxCompareFiles:
			return models.ModeIncremental, cmp.Files, nil
		case err != nil && !errors.Is(err, github.ErrNotFound):
			// A force push removes the old commit, which is a 404. Anything
			// else is worth retrying.
			return "", nil, fmt.Errorf("compare commits: %w", err)
		}
	}

	files, err := gh.ListPullRequestFiles(ctx, repo, rc.PullRequest.Number)
	if err != nil {
		return "", nil, fmt.Errorf("list pull request files: %w", err)
	}

	return models.ModeFull, files, nil
}

// loadContent adds full file content where it helps. A file that cannot be
// fetched is reviewed from its diff alone.
func (r *Runner) loadContent(ctx context.Context, gh *github.Client, repo, ref string, files []*FileInput, log *slog.Logger) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(contentParallelism)
	for _, f := range files {
		if !f.WantsContent() {
			continue
		}
		g.Go(func() error {
			content, err := gh.GetFileContent(gctx, repo, f.Path, ref)
			var limited *github.RateLimitError
			switch {
			case errors.As(err, &limited), gctx.Err() != nil:
				return err
			case err != nil:
				log.Debug("file content not loaded", "path", f.Path, "error", err)
			default:
				f.SetContent(content)
			}
			return nil
		})
	}

	return g.Wait()
}

// loadRepoConfig reads .mergemind.yml at the base commit, never the pull
// request's own head, so a pull request cannot change the rules it is
// reviewed by. A missing file is normal; a broken one is ignored with a note.
func loadRepoConfig(ctx context.Context, gh *github.Client, repo, baseSHA string) (map[string]any, string, error) {
	content, err := gh.GetFileContent(ctx, repo, RepoConfigPath, baseSHA)
	var limited *github.RateLimitError
	switch {
	case errors.Is(err, github.ErrNotFound):
		return nil, "", nil
	case errors.As(err, &limited):
		return nil, "", err
	case err != nil:
		return nil, "`" + RepoConfigPath + "` could not be read, so it was not used.", nil
	}

	values, err := ParseRepoConfig(content)
	if err != nil {
		return nil, fmt.Sprintf("`%s` was ignored: %v.", RepoConfigPath, err), nil
	}
	return values, "", nil
}

// recorder saves each model call and renews the lease. Saving fails once the
// run is superseded, which stops the remaining requests. answered counts the
// responses that are new in this attempt.
func (r *Runner) recorder(runID int64, answered *atomic.Int64) Recorder {
	return func(stage string, resp *llm.Response) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if resp.Cached {
			return r.extendLease(ctx, runID)
		}
		err := r.store.InsertLLMCall(ctx, &models.LLMCall{
			RunID:            runID,
			Stage:            stage,
			Model:            resp.Model,
			InputTokens:      resp.Usage.InputTokens,
			OutputTokens:     resp.Usage.OutputTokens,
			CacheReadTokens:  resp.Usage.CacheReadTokens,
			CacheWriteTokens: resp.Usage.CacheWriteTokens,
			CostMicroUSD:     resp.CostMicro,
			LatencyMS:        resp.Latency.Milliseconds(),
			StopReason:       resp.StopReason,
			RequestID:        resp.RequestID,
		})
		if err != nil {
			return err
		}
		answered.Add(1)

		return r.extendLease(ctx, runID)
	}
}

func (r *Runner) extendLease(ctx context.Context, runID int64) error {
	err := r.store.ExtendLease(ctx, runID, runLease)
	if errors.Is(err, repository.ErrConflict) {
		return errSuperseded
	}
	return err
}

// finish ends a running run and settles its budget. A run that was
// superseded meanwhile is settled but keeps its status.
func (r *Runner) finish(ctx context.Context, runID int64, to models.RunStatus, reason string) error {
	err := r.store.Transaction(ctx, func(tx *repository.Store) error {
		err := tx.TransitionRun(ctx, runID, models.RunRunning, to, reason)
		if err != nil && !errors.Is(err, repository.ErrConflict) {
			return err
		}
		return settleAndClose(ctx, tx, runID)
	})
	if err != nil {
		return err
	}

	r.log.Info("review ended", "run_id", runID, "status", to, "reason", reason)
	return nil
}

func (r *Runner) settle(ctx context.Context, runID int64) error {
	return r.store.Transaction(ctx, func(tx *repository.Store) error {
		return settleAndClose(ctx, tx, runID)
	})
}

// FinalizeTaskFailure fails a review when its queue task cannot be retried or
// has expired before the runner could handle it.
func (r *Runner) FinalizeTaskFailure(ctx context.Context, payload []byte, reason string) error {
	var task queue.RunReviewPayload
	if err := queue.DecodePayload(payload, &task); err != nil {
		return err
	}
	return r.failRun(ctx, task.RunID, reason)
}

func (r *Runner) failRun(ctx context.Context, runID int64, reason string) error {
	finalized := false
	err := r.store.Transaction(ctx, func(tx *repository.Store) error {
		rc, err := tx.ReviewContext(ctx, runID)
		if errors.Is(err, repository.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		switch rc.Run.Status {
		case models.RunQueued, models.RunRunning:
			if err := tx.TransitionRun(ctx, runID, rc.Run.Status, models.RunFailed, reason); errors.Is(err, repository.ErrConflict) {
				return nil
			} else if err != nil {
				return err
			}
			finalized = true
		case models.RunFailed, models.RunSkipped, models.RunSuperseded:
			// A prior terminal transition may have raced task failure before
			// its reservation was settled.
			return tx.SettleRun(ctx, runID)
		default:
			return nil
		}
		if err := tx.SettleRun(ctx, runID); err != nil {
			return err
		}
		if _, err := queue.Enqueue(ctx, tx, queue.TaskPublishReview, queue.RunReviewPayload{RunID: runID}, 0); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if finalized {
		r.log.Error("review run failed permanently", "run_id", runID, "reason", reason)
	}
	return nil
}

// settleAndClose settles a finished run's budget and queues the task that
// closes its check on GitHub.
func settleAndClose(ctx context.Context, tx *repository.Store, runID int64) error {
	if err := tx.SettleRun(ctx, runID); err != nil {
		return err
	}
	_, err := queue.Enqueue(ctx, tx, queue.TaskPublishReview, queue.RunReviewPayload{RunID: runID}, 0)
	return err
}

// ensureCheck shows an in-progress "MergeMind" check on the commit. It is
// best-effort: without the checks permission the review still runs.
func (r *Runner) ensureCheck(ctx context.Context, gh *github.Client, rc *repository.ReviewContext, log *slog.Logger) {
	if rc.Run.CheckRunID != nil {
		return
	}

	id, err := gh.CreateCheckRun(ctx, rc.Repository.FullName, github.CheckRun{
		Name:    CheckName,
		HeadSHA: rc.Run.HeadSHA,
		Status:  "in_progress",
		Output:  &github.CheckOutput{Title: "Reviewing", Summary: "MergeMind is reviewing this commit."},
	})
	if err != nil {
		log.Warn("could not create the check run", "error", err)
		return
	}
	if err := r.store.SetCheckRunID(ctx, rc.Run.ID, id); err != nil {
		log.Warn("could not save the check run", "error", err)
		return
	}
	rc.Run.CheckRunID = &id
}

func notReviewable(rc *repository.ReviewContext) string {
	switch {
	case rc.Installation.Status != models.InstallationActive:
		return "installation is " + string(rc.Installation.Status)
	case rc.Repository.RemovedAt != nil:
		return "repository access was removed"
	case !rc.Repository.Enabled:
		return "repository is disabled"
	case rc.PullRequest.State != models.PullRequestOpen:
		return "pull request is " + string(rc.PullRequest.State)
	case rc.PullRequest.Draft:
		return "pull request is a draft"
	}

	return ""
}

// asRetryAfter turns a rate limit into a delayed retry that does not use up
// the task's retries. It returns nil for any other error.
func asRetryAfter(err error) error {
	var dailyQuota *llm.DailyQuotaError
	if errors.As(err, &dailyQuota) {
		wait := time.Until(dailyQuota.ResetAt)
		if wait < time.Second {
			wait = time.Second
		}
		return &queue.RetryAfterError{After: wait, PreserveOutboxAge: true, Err: err}
	}

	var llmLimit *llm.RateLimitError
	if errors.As(err, &llmLimit) {
		return &queue.RetryAfterError{After: llmLimit.RetryAfter, Err: err}
	}
	var ghLimit *github.RateLimitError
	if errors.As(err, &ghLimit) {
		return &queue.RetryAfterError{After: ghLimit.RetryAfter, Err: err}
	}

	return nil
}

// permanent reports errors that retrying cannot fix.
func permanent(err error) bool {
	var apiErr *github.APIError
	return errors.Is(err, llm.ErrInvalidRequest) ||
		errors.Is(err, llm.ErrInvalidResponse) ||
		errors.Is(err, errNoApp) ||
		errors.Is(err, github.ErrNotFound) ||
		errors.Is(err, github.ErrUnprocessable) ||
		(errors.As(err, &apiErr) && !apiErr.Temporary())
}

// failureReason is shown to users, so it avoids internal detail.
func failureReason(err error) string {
	switch {
	case errors.Is(err, llm.ErrInvalidRequest):
		return "the AI model rejected the review request"
	case errors.Is(err, llm.ErrInvalidResponse):
		return "the AI model returned a response that did not match the required review format"
	case errors.Is(err, errNoApp):
		return errNoApp.Error()
	case errors.Is(err, github.ErrNotFound):
		return "the pull request or repository is no longer accessible"
	}

	return "the review failed after several attempts"
}

// renderSummary is the Markdown summary stored on the run and later posted
// with the review.
func renderSummary(res *Result, skipped []Skipped) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(res.Summary))

	var summaryOnly []models.Finding
	for _, f := range res.Findings {
		if f.Status == models.FindingSummaryOnly {
			summaryOnly = append(summaryOnly, f)
		}
	}
	if len(summaryOnly) > 0 {
		b.WriteString("\n\n**Other findings**\n")
		for _, f := range summaryOnly {
			fmt.Fprintf(&b, "\n- **%s** `%s:%d`: %s", f.Severity, f.Path, f.StartLine, f.Title)
		}
	}
	if len(res.Notes) > 0 {
		b.WriteString("\n\n**Notes**\n")
		for _, n := range res.Notes {
			fmt.Fprintf(&b, "\n- %s", n)
		}
	}
	if len(skipped) > 0 {
		b.WriteString("\n\n**Not reviewed**\n")
		for _, s := range skipped {
			fmt.Fprintf(&b, "\n- `%s`: %s", s.Path, s.Reason)
		}
	}

	return strings.TrimSpace(b.String())
}
