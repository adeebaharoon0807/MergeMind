package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGeminiLimiterCapsRequestsPerMinute(t *testing.T) {
	limiter := newGeminiLimiter(2, 20)
	limiter.minuteWindow = 80 * time.Millisecond

	for range 2 {
		release, err := limiter.acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		release()
	}

	acquired := make(chan struct{})
	go func() {
		release, err := limiter.acquire(context.Background())
		if err == nil {
			release()
			close(acquired)
		}
	}()

	select {
	case <-acquired:
		t.Fatal("third request was allowed inside the rate-limit window")
	case <-time.After(20 * time.Millisecond):
	}
	select {
	case <-acquired:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("request was not released after the rate-limit window")
	}
}

func TestGeminiLimiterSerializesConcurrentRequests(t *testing.T) {
	limiter := newGeminiLimiter(20, 20)
	limiter.minuteWindow = 0
	var current, maximum atomic.Int32
	var wg sync.WaitGroup

	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := limiter.acquire(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			active := current.Add(1)
			for previous := maximum.Load(); active > previous && !maximum.CompareAndSwap(previous, active); previous = maximum.Load() {
			}
			time.Sleep(time.Millisecond)
			current.Add(-1)
			release()
		}()
	}
	wg.Wait()
	if maximum.Load() != 1 {
		t.Errorf("maximum concurrent requests was %d, want 1", maximum.Load())
	}
}

func TestGeminiDailyRequestLimitReturnsResetTime(t *testing.T) {
	limiter := newGeminiLimiter(3, 1)
	release, err := limiter.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release()

	_, err = limiter.acquire(context.Background())
	var daily *DailyQuotaError
	if !errors.As(err, &daily) {
		t.Fatalf("got %v, want a daily quota error", err)
	}
	expected, err := nextGeminiDailyReset(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !daily.ResetAt.Equal(expected) {
		t.Errorf("reset at %s, want %s", daily.ResetAt, expected)
	}
}

func TestGeminiReturns503ForAsynqRetry(t *testing.T) {
	var calls atomic.Int32
	client := serveGemini(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	setFakeClock(client)
	client.maxRetries = 2

	_, err := client.Complete(context.Background(), geminiRequest())
	var transient *TransientError
	if !errors.As(err, &transient) || transient.StatusCode != http.StatusServiceUnavailable || calls.Load() != 1 {
		t.Errorf("err=%v calls=%d, want one 503 attempt returned for queue retry", err, calls.Load())
	}
}

func TestGeminiRetries429WithBoundedJitteredBackoff(t *testing.T) {
	var calls atomic.Int32
	client := serveGemini(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(geminiResponse("STOP", `{"ok":true}`)))
	})
	setFakeClock(client)
	client.maxRetries = 1

	resp, err := client.Complete(context.Background(), geminiRequest())
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || string(resp.JSON) != `{"ok":true}` {
		t.Errorf("calls=%d response=%s", calls.Load(), resp.JSON)
	}
}

func TestGeminiStopsAfterConfiguredRetries(t *testing.T) {
	var calls atomic.Int32
	client := serveGemini(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	setFakeClock(client)
	client.maxRetries = 1

	_, err := client.Complete(context.Background(), geminiRequest())
	var transient *TransientError
	if !errors.As(err, &transient) || transient.StatusCode != http.StatusServiceUnavailable || calls.Load() != 1 {
		t.Errorf("err=%v calls=%d, want a transient 503 after one HTTP attempt", err, calls.Load())
	}
}

func TestGeminiHonorsRetryAfter(t *testing.T) {
	var calls atomic.Int32
	client := serveGemini(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(geminiResponse("STOP", `{"ok":true}`)))
	})
	start := time.Now()
	current := start
	client.limiter.now = func() time.Time { return current }
	client.sleep = func(_ context.Context, delay time.Duration) error {
		current = current.Add(delay)
		return nil
	}
	client.limiter.sleep = client.sleep
	client.maxRetries = 1

	_, err := client.Complete(context.Background(), geminiRequest())
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || current.Sub(start) < 12*time.Second {
		t.Errorf("calls=%d did not wait for Retry-After", calls.Load())
	}
}

func TestGeminiCapsRetryAfter(t *testing.T) {
	resp := &http.Response{Status: "429 Too Many Requests", StatusCode: http.StatusTooManyRequests, Header: make(http.Header)}
	resp.Header.Set("Retry-After", "3600")
	if got := geminiRetryAfter(resp, geminiAPIError{}, time.Now()); got != maxGeminiRetryWait {
		t.Errorf("got retry delay %s, want cap %s", got, maxGeminiRetryWait)
	}
}

func TestGeminiDailyQuotaIsDeferredUntilPacificReset(t *testing.T) {
	var calls atomic.Int32
	body := `{"error":{"message":"quota exhausted","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaMetric":"generate_requests_per_day","quotaId":"GenerateRequestsPerDayPerProjectPerModel-FreeTier"}]}]}}`
	client := serveGemini(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(body))
	})
	client.maxRetries = 2

	_, err := client.Complete(context.Background(), geminiRequest())
	var daily *DailyQuotaError
	if !errors.As(err, &daily) {
		t.Fatalf("got %v, want a daily quota error", err)
	}
	nextReset, resetErr := nextGeminiDailyReset(time.Now())
	if resetErr != nil {
		t.Fatal(resetErr)
	}
	if !daily.ResetAt.Equal(nextReset) || !strings.Contains(daily.Error(), "daily request quota exhausted") {
		t.Errorf("unexpected daily quota error: %v", daily)
	}

	_, err = client.Complete(context.Background(), geminiRequest())
	if !errors.As(err, &daily) || calls.Load() != 1 {
		t.Errorf("daily quota was retried against Google: err=%v calls=%d", err, calls.Load())
	}
}

func TestGeminiRetryInfoIsRespected(t *testing.T) {
	now := time.Now()
	resp := &http.Response{Status: "503 Service Unavailable", StatusCode: http.StatusServiceUnavailable, Header: make(http.Header)}
	resp.Header.Set("Retry-After", "5")
	var apiErr geminiAPIError
	if err := json.Unmarshal([]byte(`{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"9s"}]}}`), &apiErr); err != nil {
		t.Fatal(err)
	}
	if got := geminiRetryAfter(resp, apiErr, now); got != 9*time.Second {
		t.Errorf("got retry delay %s, want 9s", got)
	}
}

func setFakeClock(client *Gemini) {
	current := time.Now()
	client.limiter.now = func() time.Time { return current }
	client.sleep = func(_ context.Context, delay time.Duration) error {
		current = current.Add(delay)
		return nil
	}
	client.limiter.sleep = client.sleep
}
