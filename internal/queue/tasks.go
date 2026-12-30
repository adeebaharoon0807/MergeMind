// Package queue runs background tasks.
//
// A task is written to the Postgres outbox in the same transaction as the
// change that caused it, then relayed to Redis and run by Asynq. Postgres also
// records when a task finishes, so tasks lost by Redis are sent again.
//
// Tasks run at least once and can overlap with a slow earlier attempt, so every
// handler must be idempotent. Payloads carry IDs only.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/hibiken/asynq"
)

const (
	QueueCritical    = "critical"
	QueueReview      = "review"
	QueueMaintenance = "maintenance"
)

type TaskType string

const (
	TaskProcessWebhook   TaskType = "webhook:process"
	TaskRunReview        TaskType = "review:run"
	TaskPublishReview    TaskType = "review:publish"
	TaskSyncInstallation TaskType = "installation:sync"
)

// Task payloads. They carry IDs only; handlers load current state.
type (
	ProcessWebhookPayload struct {
		DeliveryID string `json:"delivery_id"`
	}
	RunReviewPayload struct {
		RunID int64 `json:"run_id"`
	}
	SyncInstallationPayload struct {
		// GitHub's installation ID, which is known even before we store it.
		InstallationGitHubID int64 `json:"installation_github_id"`
	}
)

// DecodePayload decodes a task payload. A payload that does not decode can
// never succeed, so the error is permanent.
func DecodePayload(raw []byte, out any) error {
	if err := json.Unmarshal(raw, out); err != nil {
		return Permanent(fmt.Errorf("decode task payload: %w", err))
	}

	return nil
}

type taskConfig struct {
	queue    string
	maxRetry int
	timeout  time.Duration
}

var taskConfigs = map[TaskType]taskConfig{
	TaskProcessWebhook: {QueueCritical, 10, time.Minute},
	// A large pull request needs several model requests of a few minutes.
	TaskRunReview:        {QueueReview, 5, 30 * time.Minute},
	TaskPublishReview:    {QueueCritical, 10, 2 * time.Minute},
	TaskSyncInstallation: {QueueMaintenance, 10, 5 * time.Minute},
}

// maxTaskAge stops stale tasks. Daily-quota deferrals refresh AvailableAt so
// queued reviews stay valid until their quota window resets.
const maxTaskAge = 24 * time.Hour

// Enqueue records a task to run after delay. Pass the transaction store of the
// change that caused the task.
func Enqueue(ctx context.Context, tx *repository.Store, taskType TaskType, payload any, delay time.Duration) (string, error) {
	if _, ok := taskConfigs[taskType]; !ok {
		return "", fmt.Errorf("unknown task type %q", taskType)
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode %s payload: %w", taskType, err)
	}

	return tx.InsertOutbox(ctx, string(taskType), raw, delay)
}

// IsLastAttempt reports whether a failing handler will not be retried, so it
// can record the failure on its own records. It is false outside a worker.
func IsLastAttempt(ctx context.Context) bool {
	retried, ok := asynq.GetRetryCount(ctx)
	maxRetry, ok2 := asynq.GetMaxRetry(ctx)

	return ok && ok2 && retried >= maxRetry
}

// RetryAfterError reports a rate limit or a full concurrency slot. The task
// runs again after the delay without using up a retry.
type RetryAfterError struct {
	After             time.Duration
	PreserveOutboxAge bool
	Err               error
}

func (e *RetryAfterError) Error() string { return e.Err.Error() }
func (e *RetryAfterError) Unwrap() error { return e.Err }

// Permanent marks an error that retrying cannot fix.
func Permanent(err error) error {
	return errors.Join(err, asynq.SkipRetry)
}

func isFailure(err error) bool {
	var retryAfter *RetryAfterError

	return err != nil && !errors.As(err, &retryAfter)
}

func retryDelay(retried int, err error, task *asynq.Task) time.Duration {
	var retryAfter *RetryAfterError
	if errors.As(err, &retryAfter) && retryAfter.After > 0 {
		return retryAfter.After
	}

	return asynq.DefaultRetryDelayFunc(retried, err, task)
}
