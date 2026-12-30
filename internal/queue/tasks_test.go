package queue

import (
	"errors"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/hibiken/asynq"
)

func TestTransientGeminiErrorsConsumeReviewRetryBudget(t *testing.T) {
	err := &llm.TransientError{StatusCode: 503, Err: errors.New("provider unavailable")}
	reviewTask := taskConfigs[TaskRunReview]

	if reviewTask.maxRetry != 5 {
		t.Fatalf("review task max retries = %d, want 5", reviewTask.maxRetry)
	}
	if !isFailure(err) {
		t.Fatal("transient provider errors must count as Asynq failures")
	}
	var retryAfter *RetryAfterError
	if errors.As(err, &retryAfter) {
		t.Fatal("transient provider errors must not use non-counting delayed retries")
	}
	if delay := retryDelay(0, err, asynq.NewTask(string(TaskRunReview), nil)); delay <= 0 {
		t.Errorf("transient provider error has no Asynq retry delay: %s", delay)
	}
}
