package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := serveGroq(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "13")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":{"message":"provider unavailable: private-groq-key"}}`))
			})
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

func TestGroqUnknownModelIsRefused(t *testing.T) {
	req := groqTestRequest()
	req.Model = "openai/imaginary-model"
	if _, err := NewGroq("key", "http://127.0.0.1:1").Complete(context.Background(), req); err == nil {
		t.Error("a model without a price must be refused")
	}
}
