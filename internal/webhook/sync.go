package webhook

import (
	"context"
	"errors"
	"fmt"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
)

// SyncInstallation handles installation:sync. It makes the stored
// installation and its repositories match GitHub, repairing missed events and
// filling in details that events leave out.
func (p *Processor) SyncInstallation(ctx context.Context, payload []byte) error {
	var task queue.SyncInstallationPayload
	if err := queue.DecodePayload(payload, &task); err != nil {
		return err
	}
	if p.app == nil {
		return queue.Permanent(errNoApp)
	}

	gh, err := p.app.GetInstallation(ctx, task.InstallationGitHubID)
	if errors.Is(err, github.ErrNotFound) {
		return p.markDeleted(ctx, task.InstallationGitHubID)
	}
	if err != nil {
		return retryable(fmt.Errorf("get installation %d: %w", task.InstallationGitHubID, err))
	}

	var repos []github.Repository
	if gh.SuspendedAt == nil {
		// A suspended installation cannot create tokens.
		repos, err = p.app.Installation(gh.ID).ListInstallationRepos(ctx)
		if err != nil {
			return retryable(fmt.Errorf("list repositories for installation %d: %w", gh.ID, err))
		}
	}

	err = p.store.Transaction(ctx, func(tx *repository.Store) error {
		if err := saveInstallation(ctx, tx, gh); err != nil {
			return err
		}
		if gh.SuspendedAt != nil {
			return nil
		}

		in, err := tx.InstallationByGitHubID(ctx, gh.ID)
		if err != nil {
			return err
		}

		listed := make(map[int64]bool, len(repos))
		for i := range repos {
			listed[repos[i].ID] = true
			if err := saveRepository(ctx, tx, in.ID, &repos[i]); err != nil {
				return err
			}
		}

		stored, err := tx.Repositories(ctx, repository.InstallationScope(in.ID))
		if err != nil {
			return err
		}
		var gone []int64
		for _, r := range stored {
			if !listed[r.GitHubID] {
				gone = append(gone, r.GitHubID)
			}
		}

		return tx.MarkRepositoriesRemoved(ctx, in.ID, gone)
	})
	if errors.Is(err, errMalformed) {
		return queue.Permanent(err)
	}
	if err != nil {
		return fmt.Errorf("persist installation %d sync: %w", gh.ID, err)
	}

	p.log.Info("installation synced", "installation_github_id", gh.ID, "repositories", len(repos))
	return nil
}

func (p *Processor) markDeleted(ctx context.Context, installationGitHubID int64) error {
	in, err := p.store.InstallationByGitHubID(ctx, installationGitHubID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if in.Status == models.InstallationDeleted {
		return nil
	}

	p.app.ForgetInstallation(installationGitHubID)
	return p.store.SetInstallationStatus(ctx, in.ID, models.InstallationDeleted)
}
