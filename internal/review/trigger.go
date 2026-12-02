package review

import (
	"context"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
)

// StartReview creates a queued run for a pull request's head commit, queues
// review:run, and closes the checks of the runs it supersedes. Call it on the
// transaction of the change that caused the review.
func StartReview(ctx context.Context, tx *repository.Store, scope repository.Scope, pr *models.PullRequest, trigger models.RunTrigger) (*models.ReviewRun, error) {
	run := models.ReviewRun{
		PullRequestID: pr.ID,
		HeadSHA:       pr.HeadSHA,
		Trigger:       trigger,
		Mode:          models.ModeFull,
	}
	superseded, err := tx.CreateRun(ctx, scope, &run)
	if err != nil {
		return nil, err
	}
	if _, err := queue.Enqueue(ctx, tx, queue.TaskRunReview, queue.RunReviewPayload{RunID: run.ID}, 0); err != nil {
		return nil, err
	}

	return &run, CloseChecks(ctx, tx, superseded)
}

// CloseChecks queues review:publish for runs that ended, which completes
// their checks on GitHub.
func CloseChecks(ctx context.Context, tx *repository.Store, runIDs []int64) error {
	for _, id := range runIDs {
		if _, err := queue.Enqueue(ctx, tx, queue.TaskPublishReview, queue.RunReviewPayload{RunID: id}, 0); err != nil {
			return err
		}
	}
	return nil
}
