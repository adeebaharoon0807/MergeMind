package webhook

import (
	"context"
	"errors"
	"fmt"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/review"
)

// reviewActions start a review. Their names match models.RunTrigger.
var reviewActions = map[string]models.RunTrigger{
	"opened":           models.TriggerOpened,
	"reopened":         models.TriggerReopened,
	"synchronize":      models.TriggerSynchronize,
	"ready_for_review": models.TriggerReadyForReview,
}

func (p *Processor) pullRequest(ctx context.Context, tx *repository.Store, event *github.PullRequestEvent) (outcome, error) {
	in, err := tx.InstallationByGitHubID(ctx, event.Installation.ID)
	if errors.Is(err, repository.ErrNotFound) {
		return ignored("installation no longer exists"), nil
	}
	if err != nil {
		return outcome{}, err
	}
	scope := repository.InstallationScope(in.ID)

	repo, err := tx.RepositoryByGitHubID(ctx, scope, event.Repository.ID)
	if errors.Is(err, repository.ErrNotFound) {
		// GitHub only sends events for repositories the App can access.
		if err := saveRepository(ctx, tx, in.ID, &event.Repository); err != nil {
			return outcome{}, err
		}
		repo, err = tx.RepositoryByGitHubID(ctx, scope, event.Repository.ID)
	}
	if err != nil {
		return outcome{}, err
	}

	pr, err := PullRequestModel(repo.ID, &event.PullRequest)
	if err != nil {
		return outcome{}, err
	}
	applied, err := tx.UpsertPullRequest(ctx, pr)
	if err != nil {
		return outcome{}, err
	}
	if !applied {
		return ignored("older than the stored pull request"), nil
	}

	switch event.Action {
	case "closed":
		return processed, supersede(ctx, tx, pr.ID, "pull request closed")

	case "converted_to_draft":
		return processed, supersede(ctx, tx, pr.ID, "pull request converted to draft")
	}

	trigger, ok := reviewActions[event.Action]
	if !ok {
		return processed, nil
	}
	if reason := notReviewable(in, repo, pr, false); reason != "" {
		return outcome{status: models.DeliveryProcessed, reason: "no review: " + reason}, nil
	}

	_, err = review.StartReview(ctx, tx, scope, pr, trigger)
	return processed, err
}

func supersede(ctx context.Context, tx *repository.Store, pullRequestID int64, reason string) error {
	ids, err := tx.SupersedeActiveRuns(ctx, pullRequestID, reason)
	if err != nil {
		return err
	}
	return review.CloseChecks(ctx, tx, ids)
}

// PullRequestModel converts a pull request from an event or the REST API.
func PullRequestModel(repositoryID int64, gh *github.PullRequest) (*models.PullRequest, error) {
	if gh.Number < 1 || gh.Head.SHA == "" || gh.Base.SHA == "" || gh.UpdatedAt.IsZero() {
		return nil, fmt.Errorf("%w: pull request is missing its number, commits or update time", errMalformed)
	}

	state := models.PullRequestOpen
	switch {
	case gh.State == "closed" && gh.Merged:
		state = models.PullRequestMerged
	case gh.State == "closed":
		state = models.PullRequestClosed
	}

	association := gh.AuthorAssociation
	if association == "" {
		association = "NONE"
	}

	return &models.PullRequest{
		RepositoryID:      repositoryID,
		Number:            gh.Number,
		Title:             gh.Title,
		AuthorLogin:       gh.User.Login,
		AuthorAssociation: association,
		HeadSHA:           gh.Head.SHA,
		BaseSHA:           gh.Base.SHA,
		BaseRef:           gh.Base.Ref,
		IsFork:            gh.IsFork(),
		Draft:             gh.Draft,
		State:             state,
		GitHubUpdatedAt:   gh.UpdatedAt,
	}, nil
}

// notReviewable returns why a pull request should not be reviewed, or "".
// A requested review (force) runs even if the commit was reviewed before.
func notReviewable(in *models.Installation, repo *models.Repository, pr *models.PullRequest, force bool) string {
	switch {
	case in.Status != models.InstallationActive:
		return "installation is " + string(in.Status)
	case repo.RemovedAt != nil:
		return "repository access was removed"
	case !repo.Enabled:
		return "repository is disabled"
	case pr.State != models.PullRequestOpen:
		return "pull request is " + string(pr.State)
	case pr.Draft:
		return "pull request is a draft"
	case !force && pr.LastReviewedSHA != nil && *pr.LastReviewedSHA == pr.HeadSHA:
		return "commit was already reviewed"
	}

	return ""
}
