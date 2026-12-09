package review

import (
	"errors"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
)

func TestDailyQuotaDefersReviewUntilResetAndPreservesIt(t *testing.T) {
	resetAt := time.Now().Add(12 * time.Hour)
	retry := asRetryAfter(&llm.DailyQuotaError{ResetAt: resetAt})

	var delayed *queue.RetryAfterError
	if !errors.As(retry, &delayed) {
		t.Fatalf("got %v, want a delayed queue error", retry)
	}
	if !delayed.PreserveOutboxAge || delayed.After < 11*time.Hour || delayed.After > 12*time.Hour {
		t.Errorf("unexpected daily quota deferral: %+v", delayed)
	}
}

func TestTransientRateLimitDoesNotExtendOutboxAge(t *testing.T) {
	retry := asRetryAfter(&llm.RateLimitError{RetryAfter: time.Minute})

	var delayed *queue.RetryAfterError
	if !errors.As(retry, &delayed) {
		t.Fatalf("got %v, want a delayed queue error", retry)
	}
	if delayed.PreserveOutboxAge {
		t.Error("transient rate limits must not extend task age indefinitely")
	}
}
