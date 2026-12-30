package llm

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func testGroqTokenLimiter(limit int) (*groqTokenLimiter, *[]time.Duration) {
	now := time.Now()
	var delays []time.Duration
	limiter := newGroqTokenLimiter(limit)
	limiter.now = func() time.Time { return now }
	limiter.sleep = func(ctx context.Context, delay time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		delays = append(delays, delay)
		now = now.Add(delay)
		return nil
	}
	return limiter, &delays
}

func TestGroqTokenLimiterThrottlesAcrossRequests(t *testing.T) {
	limiter, delays := testGroqTokenLimiter(100)
	first, err := limiter.reserve(context.Background(), 70)
	if err != nil {
		t.Fatal(err)
	}
	limiter.markSent(first)

	second, err := limiter.reserve(context.Background(), 40)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || len(*delays) != 1 || (*delays)[0] < groqTokenWindow {
		t.Fatalf("second reservation was not throttled for the token window: id=%d waits=%v", second, *delays)
	}
}

func TestGroqTokenLimiterHonorsProviderResetHeaders(t *testing.T) {
	limiter, delays := testGroqTokenLimiter(100)
	limiter.observe(http.Header{
		"X-Ratelimit-Remaining-Tokens": []string{"20"},
		"X-Ratelimit-Reset-Tokens":     []string{"5s"},
	})

	if _, err := limiter.reserve(context.Background(), 30); err != nil {
		t.Fatal(err)
	}
	if len(*delays) != 1 || (*delays)[0] != 5*time.Second {
		t.Errorf("waited %v, want the provider's 5s token reset", *delays)
	}
}

func TestGroqTokenLimiterRejectsRequestsAboveBudget(t *testing.T) {
	limiter, _ := testGroqTokenLimiter(100)
	if _, err := limiter.reserve(context.Background(), 101); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("got %v, want an invalid-request error", err)
	}
}
