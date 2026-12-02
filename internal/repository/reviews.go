package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// UpsertPullRequest stores the state GitHub reported and fills in the stored
// row. It returns false, with pr set to the newer stored row, when the event
// is older than what is already known.
func (s *Store) UpsertPullRequest(ctx context.Context, pr *models.PullRequest) (bool, error) {
	res := s.db.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns: []clause.Column{{Name: "repository_id"}, {Name: "number"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"title", "author_login", "author_association", "head_sha", "base_sha", "base_ref",
				"is_fork", "draft", "state", "github_updated_at", "updated_at",
			}),
			Where: clause.Where{Exprs: []clause.Expression{
				clause.Expr{SQL: "excluded.github_updated_at >= pull_requests.github_updated_at"},
			}},
		},
		clause.Returning{},
	).Create(pr)
	if res.Error != nil {
		return false, res.Error
	}
	if res.RowsAffected > 0 {
		return true, nil
	}

	var stored models.PullRequest
	err := s.db.WithContext(ctx).
		Where("repository_id = ? AND number = ?", pr.RepositoryID, pr.Number).
		First(&stored).Error
	if err != nil {
		return false, notFound(err)
	}
	*pr = stored

	return false, nil
}

func (s *Store) scopedPullRequests(ctx context.Context, scope Scope) *gorm.DB {
	return scope.apply(s.db.WithContext(ctx).
		Joins("JOIN repositories ON repositories.id = pull_requests.repository_id"))
}

func (s *Store) PullRequest(ctx context.Context, scope Scope, id int64) (*models.PullRequest, error) {
	var pr models.PullRequest
	err := s.scopedPullRequests(ctx, scope).Where("pull_requests.id = ?", id).First(&pr).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &pr, nil
}

// CreateRun supersedes any active run on the same pull request and inserts a
// new queued run. Locking the pull request first makes concurrent callers
// take turns. It returns the IDs of the superseded runs.
func (s *Store) CreateRun(ctx context.Context, scope Scope, run *models.ReviewRun) ([]int64, error) {
	var superseded []int64

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var pr models.PullRequest
		err := New(tx).scopedPullRequests(ctx, scope).
			Clauses(clause.Locking{Strength: "UPDATE", Table: clause.Table{Name: "pull_requests"}}).
			Where("pull_requests.id = ?", run.PullRequestID).
			First(&pr).Error
		if err != nil {
			return notFound(err)
		}

		superseded, err = supersedeActiveRuns(ctx, tx, pr.ID, "a newer review was requested")
		if err != nil {
			return err
		}

		run.Status = models.RunQueued
		return tx.Create(run).Error
	})
	if err != nil {
		return nil, err
	}

	return superseded, nil
}

// SupersedeActiveRuns stops any active run on a pull request, for example
// because it was closed. It returns the IDs of the superseded runs.
func (s *Store) SupersedeActiveRuns(ctx context.Context, pullRequestID int64, reason string) ([]int64, error) {
	return supersedeActiveRuns(ctx, s.db, pullRequestID, reason)
}

func supersedeActiveRuns(ctx context.Context, db *gorm.DB, pullRequestID int64, reason string) ([]int64, error) {
	var superseded []models.ReviewRun
	err := db.WithContext(ctx).Model(&superseded).
		Clauses(clause.Returning{Columns: []clause.Column{{Name: "id"}}}).
		Where("pull_request_id = ? AND status IN ?", pullRequestID, models.ActiveRunStatuses).
		Updates(map[string]any{
			"status":           models.RunSuperseded,
			"status_reason":    reason,
			"lease_expires_at": nil,
			"finished_at":      gorm.Expr("NOW()"),
		}).Error
	if err != nil {
		return nil, err
	}

	ids := make([]int64, len(superseded))
	for i, r := range superseded {
		ids[i] = r.ID
	}

	return ids, nil
}

// TransitionRun moves a run between statuses. It returns ErrConflict if the
// run is no longer in the expected status, for example because a newer push
// superseded it.
func (s *Store) TransitionRun(ctx context.Context, id int64, from, to models.RunStatus, reason string) error {
	if !from.CanTransitionTo(to) {
		return fmt.Errorf("a review run cannot move from %s to %s", from, to)
	}

	changes := map[string]any{"status": to, "status_reason": reason}
	if to == models.RunRunning {
		changes["started_at"] = gorm.Expr("COALESCE(started_at, NOW())")
	}
	if !to.IsActive() {
		changes["finished_at"] = time.Now()
		changes["lease_expires_at"] = nil
	}

	res := s.db.WithContext(ctx).Model(&models.ReviewRun{}).
		Where("id = ? AND status = ?", id, from).
		Updates(changes)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrConflict
	}

	return nil
}

func (s *Store) scopedRuns(ctx context.Context, scope Scope) *gorm.DB {
	return scope.apply(s.db.WithContext(ctx).
		Joins("JOIN pull_requests ON pull_requests.id = review_runs.pull_request_id").
		Joins("JOIN repositories ON repositories.id = pull_requests.repository_id"))
}

func (s *Store) Run(ctx context.Context, scope Scope, id int64) (*models.ReviewRun, error) {
	var run models.ReviewRun
	err := s.scopedRuns(ctx, scope).Where("review_runs.id = ?", id).First(&run).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &run, nil
}

// Runs lists a repository's runs, newest first. Pass the last ID of one page
// as beforeID to get the next; zero starts from the newest.
func (s *Store) Runs(ctx context.Context, scope Scope, repositoryID, beforeID int64, limit int) ([]models.ReviewRun, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("limit must be between 1 and 100")
	}

	query := s.scopedRuns(ctx, scope).Where("repositories.id = ?", repositoryID)
	if beforeID > 0 {
		query = query.Where("review_runs.id < ?", beforeID)
	}

	var runs []models.ReviewRun
	err := query.Order("review_runs.id DESC").Limit(limit).Find(&runs).Error

	return runs, err
}
