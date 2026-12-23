package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func groqResponseBody(finish, text string) string {
	body, _ := json.Marshal(map[string]any{
		"id": "chatcmpl_123", "model": "openai/gpt-oss-120b",
		"choices": []map[string]any{{
			"message":       map[string]any{"role": "assistant", "content": text},
			"finish_reason": finish,
		}},
		"usage": map[string]any{
			"prompt_tokens": 1000, "completion_tokens": 200,
			"prompt_tokens_details": map[string]any{"cached_tokens": 100},
		},
	})
	return string(body)
}

func serveGroq(t *testing.T, handler http.HandlerFunc) *Groq {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewGroq("private-groq-key", server.URL)
}

func groqTestRequest() Request {
	return Request{
		Model: "openai/gpt-oss-120b", System: "system instructions", User: "untrusted diff",
		Schema: schema, MaxTokens: 1000, Effort: "high",
	}
}

func TestGroqCompleteSendsStructuredRequest(t *testing.T) {
	var body map[string]any
	client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer private-groq-key" {
			t.Error("Groq API key was not sent in the expected header")
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-request-id", "req_123")
		_, _ = w.Write([]byte(groqResponseBody("stop", `{"ok":true}`)))
	})

	resp, err := client.Complete(context.Background(), groqTestRequest())
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || resp.RequestID != "req_123" || resp.Model != "openai/gpt-oss-120b" {
		t.Errorf("unexpected response %+v", resp)
	}
	if resp.Usage.InputTokens != 900 || resp.Usage.CacheReadTokens != 100 ||
		resp.Usage.OutputTokens != 200 || resp.CostMicro != 456 {
		t.Errorf("unexpected usage or cost %+v, cost %d", resp.Usage, resp.CostMicro)
	}

	messages, _ := body["messages"].([]any)
	format, _ := body["response_format"].(map[string]any)
	jsonSchema, _ := format["json_schema"].(map[string]any)
	if body["model"] != "openai/gpt-oss-120b" || body["max_completion_tokens"] != float64(1000) ||
		body["reasoning_effort"] != "high" || len(messages) != 2 || format["type"] != "json_schema" ||
		jsonSchema["strict"] != true || jsonSchema["schema"] == nil {
		t.Errorf("unexpected Groq request: %v", body)
	}
}

func TestGroqIncompleteResponses(t *testing.T) {
	tests := map[string]struct {
		finish, text, reason string
		refusal              string
	}{
		"refusal":   {finish: "stop", reason: "refused", refusal: "cannot help"},
		"truncated": {finish: "length", text: `{"ok":`, reason: "generation stopped"},
		"not json":  {finish: "stop", text: "sorry", reason: "not valid JSON"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
				response := groqResponseBody(tt.finish, tt.text)
				if tt.refusal != "" {
					response = strings.Replace(response, `"content":""`, `"content":"","refusal":"cannot help"`, 1)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(response))
			})
			_, err := client.Complete(context.Background(), groqTestRequest())
			var incomplete *IncompleteError
			if !errors.As(err, &incomplete) || !strings.Contains(incomplete.Reason, tt.reason) {
				t.Fatalf("got %v, want an incomplete error about %q", err, tt.reason)
			}
			if incomplete.Response.CostMicro == 0 {
				t.Error("the cost of an incomplete response must still be reported")
			}
			if name == "not json" && !incomplete.InvalidOutput {
				t.Error("invalid JSON output was not marked as a permanent format failure")
			}
		})
	}
}

func TestGroqErrorClassification(t *testing.T) {
	tests := []struct {
		name          string
		status        int
		wantRate      bool
		wantTransient bool
		wantInvalid   bool
	}{
		{name: "rate limited", status: http.StatusTooManyRequests, wantRate: true},
		{name: "request timeout", status: http.StatusRequestTimeout, wantTransient: true},
		{name: "internal server error", status: http.StatusInternalServerError, wantTransient: true},
		{name: "invalid request", status: http.StatusBadRequest, wantInvalid: true},
		{name: "oversized request", status: http.StatusRequestEntityTooLarge, wantInvalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "13")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":{"message":"provider unavailable: private-groq-key"}}`))
			})
			client.maxRetries = 0
			_, err := client.Complete(context.Background(), groqTestRequest())
			if err == nil {
				t.Fatal("expected provider error")
			}
			if strings.Contains(err.Error(), "private-groq-key") {
				t.Fatal("provider error exposed the API key")
			}
			var rateLimit *RateLimitError
			if errors.As(err, &rateLimit) != tt.wantRate {
				t.Errorf("rate-limit classification: got %v, want %v", err, tt.wantRate)
			}
			var transient *TransientError
			if errors.As(err, &transient) != tt.wantTransient {
				t.Errorf("transient classification: got %v, want %v", err, tt.wantTransient)
			}
			if errors.Is(err, ErrInvalidRequest) != tt.wantInvalid {
				t.Errorf("invalid-request classification: got %v, want %v", err, tt.wantInvalid)
			}
			if tt.wantRate && rateLimit.RetryAfter.Seconds() != 13 {
				t.Errorf("got retry delay %s, want 13s", rateLimit.RetryAfter)
			}
		})
	}
}

func TestGroqRetriesTransientRateLimit(t *testing.T) {
	var calls int32
	client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
		switch atomic.AddInt32(&calls, 1) {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
			return
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"temporarily unavailable"}}`))
			return
		}
		_, _ = w.Write([]byte(groqResponseBody("stop", `{"ok":true}`)))
	})
	var delays []time.Duration
	client.backoff = func(attempt int) time.Duration { return time.Second << attempt }
	client.sleep = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	}

	if _, err := client.Complete(context.Background(), groqTestRequest()); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&calls) != 3 || len(delays) != 2 ||
		delays[0] != time.Second || delays[1] != 2*time.Second {
		t.Errorf("got %d attempts and delays %v; want exponential backoff of 1s and 2s", calls, delays)
	}
}

func TestGroqDoesNotRetryOversizedRequest(t *testing.T) {
	var calls int32
	client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`{"error":{"message":"request too large"}}`))
	})
	_, err := client.Complete(context.Background(), groqTestRequest())
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("got %v, want invalid request", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("sent oversized request %d times, want exactly once", got)
	}
}

func TestGroqValidationErrorInspectsFailedGenerationSafely(t *testing.T) {
	failedGeneration := `{"value":"private-groq-key"}`
	var calls int32
	client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message":           "Failed to validate JSON. Please adjust your prompt.",
				"failed_generation": failedGeneration,
			},
		})
	})
	client.maxRetries = 0

	_, err := client.Complete(context.Background(), groqTestRequest())
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("got %v, want a permanent invalid-request error", err)
	}
	var validation *GroqJSONValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("got %T, want a JSON validation error", err)
	}
	if validation.FailedGenerationBytes != len(failedGeneration) || !validation.FailedGenerationValidJSON {
		t.Errorf("failed_generation diagnostics were not inspected: %+v", validation)
	}
	if strings.Contains(err.Error(), failedGeneration) || strings.Contains(err.Error(), "private-groq-key") {
		t.Fatal("validation error exposed failed_generation content")
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("got %d calls, want one strict-schema attempt and one JSON-mode fallback", got)
	}
}

func TestGroqValidationFallbackUsesJSONModeOnce(t *testing.T) {
	var calls int32
	client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
		call := atomic.AddInt32(&calls, 1)
		var request struct {
			Messages []groqMessage `json:"messages"`
			Format   struct {
				Type       string         `json:"type"`
				JSONSchema map[string]any `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode Groq request: %v", err)
		}
		if call == 1 {
			if request.Format.Type != "json_schema" || request.Format.JSONSchema == nil {
				t.Errorf("first request was not strict JSON Schema mode: %+v", request.Format)
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Failed to validate JSON.","failed_generation":"{}"}}`))
			return
		}
		if request.Format.Type != "json_object" || request.Format.JSONSchema != nil ||
			len(request.Messages) == 0 || !strings.Contains(request.Messages[0].Content, `"ok"`) {
			t.Errorf("fallback request did not use JSON object mode with schema guidance: %+v", request)
		}
		_, _ = w.Write([]byte(groqResponseBody("stop", `{"ok":true}`)))
	})

	resp, err := client.Complete(context.Background(), groqTestRequest())
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || atomic.LoadInt32(&calls) != 2 {
		t.Errorf("unexpected fallback result: JSON=%s calls=%d", resp.JSON, calls)
	}
}

func TestGroqRetriesJSONValidationFailuresAfterFallback(t *testing.T) {
	var calls int32
	client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
		call := atomic.AddInt32(&calls, 1)
		var request struct {
			Format struct {
				Type string `json:"type"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode Groq request: %v", err)
		}
		if call == 1 && request.Format.Type != "json_schema" {
			t.Errorf("first request used %q, want json_schema", request.Format.Type)
		}
		if call > 1 && request.Format.Type != "json_object" {
			t.Errorf("fallback retry %d used %q, want json_object", call, request.Format.Type)
		}
		if call < 4 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Failed to validate JSON."}}`))
			return
		}
		_, _ = w.Write([]byte(groqResponseBody("stop", `{"ok":true}`)))
	})
	client.sleep = func(context.Context, time.Duration) error { return nil }
	client.backoff = func(int) time.Duration { return 0 }

	resp, err := client.Complete(context.Background(), groqTestRequest())
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || atomic.LoadInt32(&calls) != 4 {
		t.Errorf("unexpected retry result: JSON=%s calls=%d", resp.JSON, calls)
	}
}

func TestGroqSerializesConcurrentRequests(t *testing.T) {
	var active, maxActive int32
	client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
		current := atomic.AddInt32(&active, 1)
		for {
			maximum := atomic.LoadInt32(&maxActive)
			if current <= maximum || atomic.CompareAndSwapInt32(&maxActive, maximum, current) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		_, _ = w.Write([]byte(groqResponseBody("stop", `{"ok":true}`)))
	})

	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.Complete(context.Background(), groqTestRequest())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("Groq request failed: %v", err)
		}
	}
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Errorf("observed %d concurrent provider requests, want 1", got)
	}
}

func TestGroqUnknownModelIsRefused(t *testing.T) {
	req := groqTestRequest()
	req.Model = "openai/imaginary-model"
	if _, err := NewGroq("key", "http://127.0.0.1:1").Complete(context.Background(), req); err == nil {
		t.Error("a model without a price must be refused")
	}
}
