// Package webhook turns stored GitHub deliveries into database state and
// review runs.
//
// Each delivery is processed in one transaction that locks the delivery row,
// applies its effects, queues follow-up tasks and records the outcome. A task
// that runs twice therefore finds the delivery already processed and does
// nothing. Calls to GitHub happen before that transaction.
package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
)

// errMalformed marks a payload that can never be processed. The delivery is
// recorded as failed and the task completes.
var errMalformed = errors.New("malformed payload")

// errNoApp means the worker runs without GitHub App credentials.
var errNoApp = errors.New("GitHub App credentials are not configured")

// outcome is how a delivery ends when its handler does not return an error.
type outcome struct {
	status models.DeliveryStatus
	reason string
}

var processed = outcome{status: models.DeliveryProcessed}

func ignored(reason string) outcome {
	return outcome{status: models.DeliveryIgnored, reason: reason}
}

type Processor struct {
	store *repository.Store
	// app is nil when no GitHub App is configured, as in some development
	// setups. Deliveries that need the GitHub API then fail.
	app *github.App
	log *slog.Logger
	// slug is the App's URL name, used in commands such as "@slug review".
	slug string
}

func NewProcessor(store *repository.Store, app *github.App, log *slog.Logger, slug string) *Processor {
	return &Processor{store: store, app: app, log: log, slug: slug}
}

// prepared carries what prepare learned from GitHub into the transaction.
type prepared struct {
	// commandAllowed means the commenter may run the command.
	commandAllowed bool
}

// Handle processes one webhook:process task.
func (p *Processor) Handle(ctx context.Context, payload []byte) error {
	var task queue.ProcessWebhookPayload
	if err := queue.DecodePayload(payload, &task); err != nil {
		return err
	}

	delivery, err := p.store.Delivery(ctx, task.DeliveryID)
	if errors.Is(err, repository.ErrNotFound) {
		return queue.Permanent(fmt.Errorf("delivery %q does not exist", task.DeliveryID))
	}
	if err != nil {
		return err
	}
	if delivery.Status != models.DeliveryReceived {
		return nil
	}

	log := p.log.With("delivery_id", delivery.DeliveryID, "event", delivery.Event, "action", delivery.Action)

	prep, err := p.prepare(ctx, delivery)
	if err != nil {
		if errors.Is(err, errMalformed) || errors.Is(err, errNoApp) {
			return p.finish(ctx, log, delivery.DeliveryID, outcome{models.DeliveryFailed, err.Error()}, nil)
		}
		return retryable(err)
	}

	return p.finish(ctx, log, delivery.DeliveryID, processed, func(tx *repository.Store, d *models.WebhookDelivery) (outcome, error) {
		return p.apply(ctx, tx, d, prep)
	})
}

// finish locks the delivery, runs apply if it is still unprocessed, and
// records the outcome, all in one transaction. A nil apply records fixed.
func (p *Processor) finish(
	ctx context.Context,
	log *slog.Logger,
	deliveryID string,
	fixed outcome,
	apply func(*repository.Store, *models.WebhookDelivery) (outcome, error),
) error {
	var result outcome
	err := p.store.Transaction(ctx, func(tx *repository.Store) error {
		d, err := tx.LockDelivery(ctx, deliveryID)
		if err != nil {
			return err
		}
		if d.Status != models.DeliveryReceived {
			result = outcome{status: d.Status, reason: "already handled"}
			return nil
		}

		result = fixed
		if apply != nil {
			result, err = apply(tx, d)
			if errors.Is(err, errMalformed) {
				result, err = outcome{models.DeliveryFailed, err.Error()}, nil
			}
			if err != nil {
				return err
			}
		}

		return tx.MarkDelivery(ctx, d.ID, result.status, result.reason)
	})
	if err != nil {
		return retryable(err)
	}

	switch result.status {
	case models.DeliveryFailed:
		log.Error("webhook delivery failed", "reason", result.reason)
	case models.DeliveryIgnored:
		log.Debug("webhook delivery ignored", "reason", result.reason)
	default:
		log.Info("webhook delivery processed")
	}

	return nil
}

// prepare does the work that must happen outside the delivery transaction
// because it calls GitHub: fetching an installation we have not seen, and
// checking who may run a command.
func (p *Processor) prepare(ctx context.Context, d *models.WebhookDelivery) (*prepared, error) {
	switch d.Event {
	case "pull_request":
		var event github.PullRequestEvent
		if err := decode(d.Payload, &event); err != nil {
			return nil, err
		}
		return &prepared{}, p.ensureInstallation(ctx, event.Installation.ID)
	case "issue_comment", "pull_request_review_comment":
		return p.prepareCommand(ctx, d)
	}

	return &prepared{}, nil
}

// ensureInstallation stores an installation whose installation event was
// missed or arrived late.
func (p *Processor) ensureInstallation(ctx context.Context, installationID int64) error {
	if installationID == 0 {
		return fmt.Errorf("%w: no installation", errMalformed)
	}

	_, err := p.store.InstallationByGitHubID(ctx, installationID)
	if !errors.Is(err, repository.ErrNotFound) {
		return err
	}

	if p.app == nil {
		return errNoApp
	}
	in, err := p.app.GetInstallation(ctx, installationID)
	if errors.Is(err, github.ErrNotFound) {
		// Uninstalled since; apply will ignore the delivery.
		return nil
	}
	if err != nil {
		return fmt.Errorf("get installation: %w", err)
	}

	return p.store.Transaction(ctx, func(tx *repository.Store) error {
		if err := saveInstallation(ctx, tx, in); err != nil {
			return err
		}
		// Store the tenant's other repositories as well.
		return enqueueSync(ctx, tx, in.ID)
	})
}

func (p *Processor) apply(ctx context.Context, tx *repository.Store, d *models.WebhookDelivery, prep *prepared) (outcome, error) {
	switch d.Event {
	case "installation":
		var event github.InstallationEvent
		if err := decode(d.Payload, &event); err != nil {
			return outcome{}, err
		}
		return p.installation(ctx, tx, &event)

	case "installation_repositories":
		var event github.InstallationRepositoriesEvent
		if err := decode(d.Payload, &event); err != nil {
			return outcome{}, err
		}
		return p.installationRepositories(ctx, tx, &event)

	case "pull_request":
		var event github.PullRequestEvent
		if err := decode(d.Payload, &event); err != nil {
			return outcome{}, err
		}
		return p.pullRequest(ctx, tx, &event)

	case "issue_comment":
		return p.reviewCommand(ctx, tx, d, prep)

	case "pull_request_review_comment":
		return p.ignoreCommand(ctx, tx, d, prep)

	default:
		return ignored("event not handled"), nil
	}
}

func (p *Processor) installation(ctx context.Context, tx *repository.Store, event *github.InstallationEvent) (outcome, error) {
	if event.Installation.ID == 0 {
		return outcome{}, fmt.Errorf("%w: no installation", errMalformed)
	}

	switch event.Action {
	case "created":
		if err := saveInstallation(ctx, tx, &event.Installation); err != nil {
			return outcome{}, err
		}
		in, err := tx.InstallationByGitHubID(ctx, event.Installation.ID)
		if err != nil {
			return outcome{}, err
		}
		for i := range event.Repositories {
			if err := saveRepository(ctx, tx, in.ID, &event.Repositories[i]); err != nil {
				return outcome{}, err
			}
		}
		// The event lists repositories without their default branch.
		return processed, enqueueSync(ctx, tx, event.Installation.ID)

	case "deleted", "suspend", "unsuspend":
		in, err := tx.InstallationByGitHubID(ctx, event.Installation.ID)
		if errors.Is(err, repository.ErrNotFound) {
			return ignored("unknown installation"), nil
		}
		if err != nil {
			return outcome{}, err
		}
		status := map[string]models.InstallationStatus{
			"deleted":   models.InstallationDeleted,
			"suspend":   models.InstallationSuspended,
			"unsuspend": models.InstallationActive,
		}[event.Action]
		if err := tx.SetInstallationStatus(ctx, in.ID, status); err != nil {
			return outcome{}, err
		}
		if status == models.InstallationDeleted && p.app != nil {
			p.app.ForgetInstallation(event.Installation.ID)
		}
		return processed, nil

	default:
		return ignored("action not handled"), nil
	}
}

func (p *Processor) installationRepositories(ctx context.Context, tx *repository.Store, event *github.InstallationRepositoriesEvent) (outcome, error) {
	if event.Installation.ID == 0 {
		return outcome{}, fmt.Errorf("%w: no installation", errMalformed)
	}
	if event.Action != "added" && event.Action != "removed" {
		return ignored("action not handled"), nil
	}

	// The event carries the full installation, so a missed install event is
	// repaired here too.
	in, err := tx.InstallationByGitHubID(ctx, event.Installation.ID)
	if errors.Is(err, repository.ErrNotFound) {
		if err := saveInstallation(ctx, tx, &event.Installation); err != nil {
			return outcome{}, err
		}
		in, err = tx.InstallationByGitHubID(ctx, event.Installation.ID)
	}
	if err != nil {
		return outcome{}, err
	}

	if event.Action == "removed" {
		ids := make([]int64, len(event.RepositoriesRemoved))
		for i, r := range event.RepositoriesRemoved {
			ids[i] = r.ID
		}
		return processed, tx.MarkRepositoriesRemoved(ctx, in.ID, ids)
	}

	for i := range event.RepositoriesAdded {
		if err := saveRepository(ctx, tx, in.ID, &event.RepositoriesAdded[i]); err != nil {
			return outcome{}, err
		}
	}

	return processed, enqueueSync(ctx, tx, event.Installation.ID)
}

func decode(raw []byte, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: %v", errMalformed, err)
	}

	return nil
}

func enqueueSync(ctx context.Context, tx *repository.Store, installationGitHubID int64) error {
	_, err := queue.Enqueue(ctx, tx, queue.TaskSyncInstallation,
		queue.SyncInstallationPayload{InstallationGitHubID: installationGitHubID}, 0)
	return err
}

// saveInstallation stores an installation as GitHub describes it, including
// whether it is suspended. A reinstalled tenant becomes active again.
func saveInstallation(ctx context.Context, tx *repository.Store, gh *github.Installation) error {
	if gh.Account.ID == 0 || gh.Account.Login == "" {
		return fmt.Errorf("%w: installation has no account", errMalformed)
	}
	accountType := gh.Account.Type
	if accountType != "Organization" {
		// GitHub also reports "Bot" and "Enterprise"; they behave like users.
		accountType = "User"
	}

	in := models.Installation{
		GitHubID:     gh.ID,
		AccountID:    gh.Account.ID,
		AccountLogin: gh.Account.Login,
		AccountType:  accountType,
	}
	if err := tx.UpsertInstallation(ctx, &in); err != nil {
		return err
	}

	want := models.InstallationActive
	if gh.SuspendedAt != nil {
		want = models.InstallationSuspended
	}
	if in.Status == want {
		return nil
	}

	return tx.SetInstallationStatus(ctx, in.ID, want)
}

func saveRepository(ctx context.Context, tx *repository.Store, installationID int64, gh *github.Repository) error {
	if gh.ID == 0 || gh.FullName == "" {
		return fmt.Errorf("%w: repository has no ID or name", errMalformed)
	}

	return tx.UpsertRepository(ctx, &models.Repository{
		InstallationID: installationID,
		GitHubID:       gh.ID,
		Name:           gh.Name,
		FullName:       gh.FullName,
		Private:        gh.Private,
		DefaultBranch:  gh.DefaultBranch,
	})
}

// retryable turns GitHub errors into the queue's retry policy.
func retryable(err error) error {
	var rateLimited *github.RateLimitError
	if errors.As(err, &rateLimited) {
		return &queue.RetryAfterError{After: rateLimited.RetryAfter, Err: err}
	}

	var apiErr *github.APIError
	if errors.As(err, &apiErr) && !apiErr.Temporary() {
		return queue.Permanent(err)
	}

	return err
}
