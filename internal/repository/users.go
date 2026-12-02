package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// UpsertUser records a login and fills in the stored row.
func (s *Store) UpsertUser(ctx context.Context, u *models.User) error {
	u.LastLoginAt = time.Now()
	return s.db.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns:   []clause.Column{{Name: "github_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"login", "avatar_url", "last_login_at"}),
		},
		clause.Returning{},
	).Create(u).Error
}

func (s *Store) InsertAudit(ctx context.Context, e *models.AuditEvent) error {
	if len(e.Details) == 0 {
		e.Details = json.RawMessage(`{}`)
	}
	return s.db.WithContext(ctx).Create(e).Error
}

// AuditEvents returns a tenant's most recent audit entries.
func (s *Store) AuditEvents(ctx context.Context, installationID int64, limit int) ([]models.AuditEvent, error) {
	var events []models.AuditEvent
	err := s.db.WithContext(ctx).Where("installation_id = ?", installationID).
		Order("id DESC").Limit(limit).Find(&events).Error
	return events, err
}

// InstallationsByGitHubIDs returns the active and suspended installations
// among the given GitHub IDs. Deleted ones are left out.
func (s *Store) InstallationsByGitHubIDs(ctx context.Context, githubIDs []int64) ([]models.Installation, error) {
	var ins []models.Installation
	if len(githubIDs) == 0 {
		return ins, nil
	}
	err := s.db.WithContext(ctx).
		Where("github_id IN ? AND status <> ?", githubIDs, models.InstallationDeleted).
		Find(&ins).Error
	return ins, err
}

// RepositoriesByGitHubIDs returns a tenant's current repositories among the
// given GitHub IDs.
func (s *Store) RepositoriesByGitHubIDs(ctx context.Context, installationID int64, githubIDs []int64) ([]models.Repository, error) {
	var repos []models.Repository
	if len(githubIDs) == 0 {
		return repos, nil
	}
	err := s.db.WithContext(ctx).
		Where("installation_id = ? AND github_id IN ? AND removed_at IS NULL", installationID, githubIDs).
		Find(&repos).Error
	return repos, err
}

// UpdateRepository changes the tenant-owned fields of a repository. Nil
// arguments are left unchanged.
func (s *Store) UpdateRepository(ctx context.Context, scope Scope, id int64, enabled *bool, settings json.RawMessage) error {
	changes := map[string]any{}
	if enabled != nil {
		changes["enabled"] = *enabled
	}
	if settings != nil {
		changes["settings"] = gorm.Expr("CAST(? AS jsonb)", string(settings))
	}
	if len(changes) == 0 {
		return nil
	}
	changes["updated_at"] = gorm.Expr("NOW()")

	res := scope.apply(s.db.WithContext(ctx).Model(&models.Repository{})).
		Where("repositories.id = ? AND repositories.removed_at IS NULL", id).
		Updates(changes)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// UsagePeriods returns a tenant's spend for its most recent months, newest
// first.
func (s *Store) UsagePeriods(ctx context.Context, installationID int64, months int) ([]models.UsagePeriod, error) {
	var periods []models.UsagePeriod
	err := s.db.WithContext(ctx).Where("installation_id = ?", installationID).
		Order("period DESC").Limit(months).Find(&periods).Error
	return periods, err
}

// LatestRuns returns the newest run of each listed repository, keyed by
// repository ID.
func (s *Store) LatestRuns(ctx context.Context, scope Scope, repositoryIDs []int64) (map[int64]models.ReviewRun, error) {
	out := map[int64]models.ReviewRun{}
	if len(repositoryIDs) == 0 {
		return out, nil
	}

	var rows []struct {
		models.ReviewRun
		RepositoryID int64
	}
	err := s.scopedRuns(ctx, scope).Model(&models.ReviewRun{}).
		Select("DISTINCT ON (pull_requests.repository_id) review_runs.*, pull_requests.repository_id AS repository_id").
		Where("pull_requests.repository_id IN ?", repositoryIDs).
		Order("pull_requests.repository_id, review_runs.id DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.RepositoryID] = r.ReviewRun
	}

	return out, nil
}

// PullRequestsByIDs loads pull requests by ID, keyed by ID.
func (s *Store) PullRequestsByIDs(ctx context.Context, scope Scope, ids []int64) (map[int64]models.PullRequest, error) {
	out := map[int64]models.PullRequest{}
	if len(ids) == 0 {
		return out, nil
	}
	var prs []models.PullRequest
	if err := s.scopedPullRequests(ctx, scope).Where("pull_requests.id IN ?", ids).Find(&prs).Error; err != nil {
		return nil, err
	}
	for _, pr := range prs {
		out[pr.ID] = pr
	}
	return out, nil
}
