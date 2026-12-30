// Package llm calls a language model for structured JSON output.
//
// The review engine depends only on the Client interface, so tests use a fake
// and the provider can change without touching review logic.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Request asks for one JSON object that matches Schema.
type Request struct {
	Model      string
	RunID      int64
	Stage      string
	BatchIndex int
	BatchCount int
	// System is the stable instruction prompt. It is cached, so it must not
	// contain anything that varies per request.
	System string
	// User holds the material to work on. It may contain untrusted text.
	User      string
	Schema    json.RawMessage
	MaxTokens int64
	Effort    string
}

type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
}

type Response struct {
	// JSON is the model's output, already checked to be valid JSON.
	JSON json.RawMessage
	// Model is the model that answered, which differs from the request's
	// after a refusal fallback.
	Model      string
	Usage      Usage
	CostMicro  int64
	StopReason string
	RequestID  string
	Latency    time.Duration
	// Cached means an earlier attempt already received and paid for this.
	Cached bool
}

type Client interface {
	Complete(ctx context.Context, req Request) (*Response, error)
}

// RateLimitError means the provider asked us to slow down or is overloaded.
type RateLimitError struct {
	RetryAfter time.Duration
	Err        error
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("llm: rate limited, retry after %s: %v", e.RetryAfter, e.Err)
}
func (e *RateLimitError) Unwrap() error { return e.Err }

// TransientError means the provider returned a timeout or server error.
// Unlike RateLimitError, task queues should count it against retry limits.
type TransientError struct {
	StatusCode int
	RetryAfter time.Duration
	Err        error
}

func (e *TransientError) Error() string {
	if e.StatusCode == http.StatusRequestTimeout {
		return fmt.Sprintf("llm: provider request timed out (HTTP %d): %v", e.StatusCode, e.Err)
	}
	return fmt.Sprintf("llm: provider server error (HTTP %d): %v", e.StatusCode, e.Err)
}
func (e *TransientError) Unwrap() error { return e.Err }

// DailyQuotaError means the provider's per-day quota is exhausted. ResetAt
// is when the worker should let queued work try again.
type DailyQuotaError struct {
	ResetAt time.Time
}

func (e *DailyQuotaError) Error() string {
	return fmt.Sprintf("llm: daily request quota exhausted; queued review will retry after %s", e.ResetAt.Format(time.RFC3339))
}

// IncompleteError means the model answered but the output cannot be used:
// a refusal, or output cut off at the token limit. The response is still
// returned so its cost can be recorded.
type IncompleteError struct {
	Response      *Response
	Reason        string
	InvalidOutput bool
}

func (e *IncompleteError) Error() string { return "llm: incomplete response: " + e.Reason }

// ErrInvalidRequest means the provider rejected the request itself; sending
// it again cannot succeed.
var ErrInvalidRequest = errors.New("llm: invalid request")

// ErrInvalidResponse means the provider returned output that does not match
// the structured response contract.
var ErrInvalidResponse = errors.New("llm: invalid structured response")
