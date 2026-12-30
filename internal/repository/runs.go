package repository

import (
	"context"
	"errors"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ReviewContext is everything a review worker needs about a run.
type ReviewContext struct {
	Run          models.ReviewRun
	PullRequest  models.PullRequest
	Repository   models.Repository
	Installation models.Installation
}

// Scope returns the scope of the run's tenant.
func (rc *ReviewContext) Scope() Scope {
	return InstallationScope(rc.Installation.ID)
}

// ReviewContext loads a run with its pull request, repository and tenant. It
// is for system work that starts from a run ID.
func (s *Store) ReviewContext(ctx context.Context, runID int64) (*ReviewContext, error) {
	var rc ReviewContext
	db := s.db.WithContext(ctx)
	if err := db.First(&rc.Run, runID).Error; err != nil {
		return nil, notFound(err)
	}
	if err := db.First(&rc.PullRequest, rc.Run.PullRequestID).Error; err != nil {
		return nil, notFound(err)
	}
	if err := db.First(&rc.Repository, rc.PullRequest.RepositoryID).Error; err != nil {
		return nil, notFound(err)
	}
	if err := db.First(&rc.Installation, rc.Repository.InstallationID).Error; err != nil {
		return nil, notFound(err)
	}

	return &rc, nil
}

// StartRun claims a run for one worker until the lease expires. A queued run,
// or a running one whose worker stopped renewing its lease, can be claimed.
// It returns ErrConflict if the run is finished, superseded or held.
func (s *Store) StartRun(ctx context.Context, runID int64, lease time.Duration) error {
	res := s.db.WithContext(ctx).Model(&models.ReviewRun{}).
		Where("id = ?", runID).
		Where("status = ? OR (status = ? AND (lease_expires_at IS NULL OR lease_expires_at < NOW()))", models.RunQueued, models.RunRunning).
		Updates(map[string]any{
			"status":           models.RunRunning,
			"attempt":          gorm.Expr("attempt + 1"),
			"lease_expires_at": gorm.Expr("NOW() + make_interval(secs => ?)", lease.Seconds()),
			"started_at":       gorm.Expr("COALESCE(started_at, NOW())"),
			"updated_at":       gorm.Expr("NOW()"),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrConflict
	}

	return nil
}

// ExtendLease renews a running run's lease. ErrConflict means the run is no
// longer running, for example because it was superseded.
func (s *Store) ExtendLease(ctx context.Context, runID int64, lease time.Duration) error {
	res := s.db.WithContext(ctx).Model(&models.ReviewRun{}).
		Where("id = ? AND status = ?", runID, models.RunRunning).
		Update("lease_expires_at", gorm.Expr("NOW() + make_interval(secs => ?)", lease.Seconds()))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrConflict
	}

	return nil
}

// ReleaseLease lets the next attempt claim a running run at once.
func (s *Store) ReleaseLease(ctx context.Context, runID int64) error {
	return s.db.WithContext(ctx).Model(&models.ReviewRun{}).
		Where("id = ? AND status = ?", runID, models.RunRunning).
		Update("lease_expires_at", gorm.Expr("NOW()")).Error
}

func (s *Store) InsertLLMCall(ctx context.Context, call *models.LLMCall) error {
	return s.db.WithContext(ctx).Create(call).Error
}

// KnownFingerprints returns the fingerprints of findings already posted on a
// pull request or dismissed by its authors, which reviews do not repeat.
func (s *Store) KnownFingerprints(ctx context.Context, pullRequestID int64) (map[string]bool, error) {
	var fps []string
	err := s.db.WithContext(ctx).Model(&models.Finding{}).
		Joins("JOIN review_runs ON review_runs.id = findings.run_id").
		Where("review_runs.pull_request_id = ? AND findings.status IN ?", pullRequestID,
			[]string{models.FindingPublished, models.FindingResolved}).
		Distinct().Pluck("findings.fingerprint", &fps).Error
	if err != nil {
		return nil, err
	}

	set := make(map[string]bool, len(fps))
	for _, fp := range fps {
		set[fp] = true
	}

	return set, nil
}

// ReplaceFindings stores a run's findings, replacing those of an earlier
// attempt.
func (s *Store) ReplaceFindings(ctx context.Context, runID int64, findings []models.Finding) error {
	db := s.db.WithContext(ctx)
	if err := db.Where("run_id = ?", runID).Delete(&models.Finding{}).Error; err != nil {
		return err
	}
	if len(findings) == 0 {
		return nil
	}
	for i := range findings {
		findings[i].ID = 0
		findings[i].RunID = runID
	}

	return db.Create(&findings).Error
}

// RunResult is what a finished review records on its run.
type RunResult struct {
	Mode          models.RunMode
	Model         string
	PromptVersion string
	Summary       string
}

func (s *Store) SaveRunResult(ctx context.Context, runID int64, r RunResult) error {
	return s.db.WithContext(ctx).Model(&models.ReviewRun{}).Where("id = ?", runID).Updates(map[string]any{
		"mode":           r.Mode,
		"model":          r.Model,
		"prompt_version": r.PromptVersion,
		"summary":        r.Summary,
	}).Error
}

func monthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// lockRun locks a run for the rest of the transaction.
func lockRun(ctx context.Context, tx *gorm.DB, runID int64) (*models.ReviewRun, error) {
	var run models.ReviewRun
	err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).First(&run, runID).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &run, nil
}

// ReserveBudget holds amount from the tenant's monthly budget for a run. It
// returns false if the budget cannot cover it. A run that already holds a
// reservation, as on a retry, keeps it. A tenant's first run in a month
// creates the month with defaultLimit.
func (s *Store) ReserveBudget(ctx context.Context, installationID, runID, amount, defaultLimit int64) (bool, error) {
	if amount < 0 {
		return false, errors.New("a reservation cannot be negative")
	}

	reserved := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		run, err := lockRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		if run.ReservedMicroUSD > 0 {
			reserved = true
			return nil
		}

		period := monthOf(time.Now())
		if run.StartedAt != nil {
			period = monthOf(*run.StartedAt)
		}
		err = tx.Exec(
			`INSERT INTO usage_periods (installation_id, period, limit_micro_usd) VALUES (?, ?, ?)
			 ON CONFLICT (installation_id, period) DO NOTHING`,
			installationID, period, defaultLimit,
		).Error
		if err != nil {
			return err
		}

		res := tx.Exec(
			`UPDATE usage_periods
			 SET reserved_micro_usd = reserved_micro_usd + ?, updated_at = NOW()
			 WHERE installation_id = ? AND period = ?
			   AND spent_micro_usd + reserved_micro_usd + ? <= limit_micro_usd`,
			amount, installationID, period, amount,
		)
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		reserved = true

		return tx.Model(&models.ReviewRun{}).Where("id = ?", runID).Update("reserved_micro_usd", amount).Error
	})

	return reserved, err
}

// SettleRun records a finished run's totals from its LLM calls and turns its
// reservation into actual spend. Call it in the transaction that finishes the
// run. It is safe to call more than once.
func (s *Store) SettleRun(ctx context.Context, runID int64) error {
	db := s.db.WithContext(ctx)
	run, err := lockRun(ctx, db, runID)
	if err != nil {
		return err
	}

	// Saved responses only serve further attempts, and there will be none.
	if err := db.Exec("DELETE FROM run_responses WHERE run_id = ?", runID).Error; err != nil {
		return err
	}

	var totals struct {
		Input, Output, Cost int64
	}
	err = db.Model(&models.LLMCall{}).Where("run_id = ?", runID).
		Select("COALESCE(SUM(input_tokens + cache_read_tokens + cache_write_tokens), 0) AS input, " +
			"COALESCE(SUM(output_tokens), 0) AS output, COALESCE(SUM(cost_micro_usd), 0) AS cost").
		Scan(&totals).Error
	if err != nil {
		return err
	}

	err = db.Model(&models.ReviewRun{}).Where("id = ?", runID).Updates(map[string]any{
		"input_tokens":       totals.Input,
		"output_tokens":      totals.Output,
		"cost_micro_usd":     totals.Cost,
		"reserved_micro_usd": 0,
	}).Error
	if err != nil || run.ReservedMicroUSD == 0 {
		// Nothing was reserved, so nothing was spent against the budget.
		return err
	}

	var installationID int64
	err = db.Table("pull_requests").
		Joins("JOIN repositories ON repositories.id = pull_requests.repository_id").
		Where("pull_requests.id = ?", run.PullRequestID).
		Pluck("repositories.installation_id", &installationID).Error
	if err != nil {
		return err
	}

	period := monthOf(time.Now())
	if run.StartedAt != nil {
		period = monthOf(*run.StartedAt)
	}

	return db.Exec(
		`UPDATE usage_periods
		 SET reserved_micro_usd = GREATEST(reserved_micro_usd - ?, 0),
		     spent_micro_usd = spent_micro_usd + ?,
		     run_count = run_count + 1,
		     updated_at = NOW()
		 WHERE installation_id = ? AND period = ?`,
		run.ReservedMicroUSD, totals.Cost, installationID, period,
	).Error
}

// UsagePeriod returns a tenant's spend for the month containing t.
func (s *Store) UsagePeriod(ctx context.Context, installationID int64, t time.Time) (*models.UsagePeriod, error) {
	var p models.UsagePeriod
	err := s.db.WithContext(ctx).
		Where("installation_id = ? AND period = ?", installationID, monthOf(t)).
		First(&p).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &p, nil
}

func (s *Store) SetCheckRunID(ctx context.Context, runID, checkRunID int64) error {
	return s.db.WithContext(ctx).Model(&models.ReviewRun{}).Where("id = ?", runID).
		Update("check_run_id", checkRunID).Error
}

// SetGitHubReviewID records the posted review. It is saved on its own, right
// after posting, so a retry adopts the review instead of posting another.
func (s *Store) SetGitHubReviewID(ctx context.Context, runID, reviewID int64) error {
	return s.db.WithContext(ctx).Model(&models.ReviewRun{}).Where("id = ?", runID).
		Update("github_review_id", reviewID).Error
}

// Findings returns a run's findings in a stable order.
func (s *Store) Findings(ctx context.Context, runID int64) ([]models.Finding, error) {
	var findings []models.Finding
	err := s.db.WithContext(ctx).Where("run_id = ?", runID).Order("id").Find(&findings).Error
	return findings, err
}

// MarkFindingsPublished records the GitHub comment of each posted finding.
func (s *Store) MarkFindingsPublished(ctx context.Context, runID int64, commentIDs map[int64]int64) error {
	for findingID, commentID := range commentIDs {
		err := s.db.WithContext(ctx).Model(&models.Finding{}).
			Where("id = ? AND run_id = ?", findingID, runID).
			Updates(map[string]any{"status": models.FindingPublished, "github_comment_id": commentID}).Error
		if err != nil {
			return err
		}
	}

	return nil
}

// MoveFindingsToSummary turns a run's inline candidates into summary-only
// findings, when GitHub refused the inline comments.
func (s *Store) MoveFindingsToSummary(ctx context.Context, runID int64) error {
	return s.db.WithContext(ctx).Model(&models.Finding{}).
		Where("run_id = ? AND status = ?", runID, models.FindingCandidate).
		Update("status", models.FindingSummaryOnly).Error
}

func (s *Store) SetLastReviewedSHA(ctx context.Context, pullRequestID int64, sha string) error {
	return s.db.WithContext(ctx).Model(&models.PullRequest{}).Where("id = ?", pullRequestID).
		Update("last_reviewed_sha", sha).Error
}

// FindingByCommentID finds the finding MergeMind posted as a GitHub comment
// on a pull request.
func (s *Store) FindingByCommentID(ctx context.Context, pullRequestID, commentID int64) (*models.Finding, error) {
	var f models.Finding
	err := s.db.WithContext(ctx).
		Joins("JOIN review_runs ON review_runs.id = findings.run_id").
		Where("review_runs.pull_request_id = ? AND findings.github_comment_id = ?", pullRequestID, commentID).
		First(&f).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &f, nil
}

func (s *Store) SetFindingStatus(ctx context.Context, findingID int64, status models.FindingStatus) error {
	return s.db.WithContext(ctx).Model(&models.Finding{}).Where("id = ?", findingID).
		Update("status", status).Error
}

// PullRequestByNumber finds a pull request of a repository.
func (s *Store) PullRequestByNumber(ctx context.Context, scope Scope, repositoryID int64, number int) (*models.PullRequest, error) {
	var pr models.PullRequest
	err := s.scopedPullRequests(ctx, scope).
		Where("pull_requests.repository_id = ? AND pull_requests.number = ?", repositoryID, number).
		First(&pr).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &pr, nil
}
