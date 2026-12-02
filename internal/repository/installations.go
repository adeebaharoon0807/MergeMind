package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// UpsertInstallation creates or updates an installation by its GitHub ID and
// fills in the stored row. It does not change the status of an existing row.
func (s *Store) UpsertInstallation(ctx context.Context, in *models.Installation) error {
	return s.db.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns:   []clause.Column{{Name: "github_id"}},
			DoUpdates: clause.AssignmentColumns([]string{"account_id", "account_login", "account_type", "updated_at"}),
		},
		clause.Returning{},
	).Create(in).Error
}

func (s *Store) InstallationByGitHubID(ctx context.Context, githubID int64) (*models.Installation, error) {
	var in models.Installation
	err := s.db.WithContext(ctx).Where("github_id = ?", githubID).First(&in).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &in, nil
}

// SetInstallationStatus updates the status and its matching timestamp.
func (s *Store) SetInstallationStatus(ctx context.Context, id int64, status models.InstallationStatus) error {
	changes := map[string]any{"status": status, "suspended_at": nil, "deleted_at": nil}
	switch status {
	case models.InstallationActive:
	case models.InstallationSuspended:
		changes["suspended_at"] = time.Now()
	case models.InstallationDeleted:
		changes["deleted_at"] = time.Now()
	default:
		return fmt.Errorf("unknown installation status %q", status)
	}

	res := s.db.WithContext(ctx).Model(&models.Installation{}).Where("id = ?", id).Updates(changes)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// UpsertRepository creates or updates a repository by its GitHub ID and fills
// in the stored row. A removed repository becomes active again. Settings and
// the enabled flag belong to the tenant and are never overwritten.
func (s *Store) UpsertRepository(ctx context.Context, repo *models.Repository) error {
	return s.db.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns: []clause.Column{{Name: "github_id"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"installation_id", "name", "full_name", "private", "default_branch", "removed_at", "updated_at",
			}),
		},
		clause.Returning{},
	).Create(repo).Error
}

// MarkRepositoriesRemoved records that the tenant revoked access.
func (s *Store) MarkRepositoriesRemoved(ctx context.Context, installationID int64, githubIDs []int64) error {
	if len(githubIDs) == 0 {
		return nil
	}

	return s.db.WithContext(ctx).Model(&models.Repository{}).
		Where("installation_id = ? AND github_id IN ? AND removed_at IS NULL", installationID, githubIDs).
		Update("removed_at", gorm.Expr("NOW()")).Error
}

func (s *Store) Repository(ctx context.Context, scope Scope, id int64) (*models.Repository, error) {
	var repo models.Repository
	err := scope.apply(s.db.WithContext(ctx)).
		Where("repositories.id = ? AND repositories.removed_at IS NULL", id).
		First(&repo).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &repo, nil
}

// RepositoryByGitHubID finds a repository, including one whose access was
// removed, so callers can tell "removed" from "never seen".
func (s *Store) RepositoryByGitHubID(ctx context.Context, scope Scope, githubID int64) (*models.Repository, error) {
	var repo models.Repository
	err := scope.apply(s.db.WithContext(ctx)).
		Where("repositories.github_id = ?", githubID).
		First(&repo).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &repo, nil
}

func (s *Store) Repositories(ctx context.Context, scope Scope) ([]models.Repository, error) {
	var repos []models.Repository
	err := scope.apply(s.db.WithContext(ctx)).
		Where("repositories.removed_at IS NULL").
		Order("repositories.full_name").
		Find(&repos).Error

	return repos, err
}
