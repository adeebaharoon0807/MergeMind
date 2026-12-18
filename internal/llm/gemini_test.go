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

func geminiResponse(finish, text string) string {
	body, _ := json.Marshal(map[string]any{
		"candidates": []map[string]any{{
			"content":      map[string]any{"parts": []map[string]any{{"text": text}}},
			"finishReason": finish,
		}},
		"modelVersion": "gemini-3.8-flash",
		"responseId":   "response_123",
		"usageMetadata": map[string]any{
			"promptTokenCount": 1000, "cachedContentTokenCount": 100,
			"candidatesTokenCount": 200, "thoughtsTokenCount": 50,
		},
	})
	return string(body)
}

func serveGemini(t *testing.T, handler http.HandlerFunc) *Gemini {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewGemini("private-gemini-key", server.URL)
	client.maxRetries = 0
	client.limiter.minuteWindow = 0
	return client
}

func geminiRequest() Request {
	return Request{
		Model: "gemini-3.8-flash", System: "system instructions", User: "untrusted diff",
		Schema: schema, MaxTokens: 1000, Effort: "high",
	}
}

func TestGeminiCompleteSendsStructuredRequest(t *testing.T) {
	var body map[string]any
	client := serveGemini(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/models/gemini-3.8-flash:generateContent" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("x-goog-api-key") != "private-gemini-key" {
			t.Error("Gemini API key was not sent in the expected header")
		}
		if r.URL.RawQuery != "" {
			t.Errorf("Gemini API key must not be sent in the URL: %s", r.URL)
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-goog-request-id", "req_123")
		_, _ = w.Write([]byte(geminiResponse("STOP", `{"ok":true}`)))
	})

	resp, err := client.Complete(context.Background(), geminiRequest())
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || resp.RequestID != "req_123" || resp.Model != "gemini-3.8-flash" {
		t.Errorf("unexpected response %+v", resp)
	}
	if resp.Usage.InputTokens != 900 || resp.Usage.CacheReadTokens != 100 || resp.Usage.OutputTokens != 250 {
		t.Errorf("unexpected usage %+v", resp.Usage)
	}
	// 900*0.75 + 100*0.075 + (200+50)*3.75 = 1620 micro-dollars.
	if resp.CostMicro != 1620 {
		t.Errorf("got cost %d, want 1620", resp.CostMicro)
	}

	systemInstruction, _ := body["systemInstruction"].(map[string]any)
	systemParts, _ := systemInstruction["parts"].([]any)
	contents, _ := body["contents"].([]any)
	generation, _ := body["generationConfig"].(map[string]any)
	thinking, _ := generation["thinkingConfig"].(map[string]any)
	if len(systemParts) != 1 || systemParts[0].(map[string]any)["text"] != "system instructions" ||
		len(contents) != 1 || generation["responseMimeType"] != "application/json" ||
		generation["responseJsonSchema"] == nil || generation["maxOutputTokens"] != float64(1000) ||
		thinking["thinkingLevel"] != "HIGH" {
		t.Errorf("unexpected structured generation request: %v", body)
	}
}

func TestGeminiIncompleteResponses(t *testing.T) {
	tests := map[string]struct {
		response string
		reason   string
	}{
		"truncated": {
			response: geminiResponse("MAX_TOKENS", `{"ok":`),
			reason:   "MAX_TOKENS",
		},
		"blocked": {
			response: `{"candidates":[],"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":1000}}`,
			reason:   "SAFETY",
		},
		"not json": {
			response: geminiResponse("STOP", "not json"),
			reason:   "not valid JSON",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			client := serveGemini(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.response))
			})
			_, err := client.Complete(context.Background(), geminiRequest())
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

func TestGeminiErrorClassificationDoesNotExposeKey(t *testing.T) {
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
		{name: "bad gateway", status: http.StatusBadGateway, wantTransient: true},
		{name: "service unavailable", status: http.StatusServiceUnavailable, wantTransient: true},
		{name: "gateway timeout", status: http.StatusGatewayTimeout, wantTransient: true},
		{name: "server error upper bound", status: 599, wantTransient: true},
		{name: "invalid request", status: http.StatusBadRequest, wantInvalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := serveGemini(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "13")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(`{"error":{"message":"provider unavailable: private-gemini-key"}}`))
			})
			_, err := client.Complete(context.Background(), geminiRequest())
			if err == nil {
				t.Fatal("expected provider error")
			}
			if strings.Contains(err.Error(), "private-gemini-key") {
				t.Fatal("provider error exposed the API key")
			}
			if tt.wantTransient {
				var transient *TransientError
				if !errors.As(err, &transient) || transient.StatusCode != tt.status {
					t.Errorf("transient classification: got %v, want HTTP %d", err, tt.status)
				}
				if !strings.Contains(err.Error(), "provider unavailable") {
					t.Errorf("useful provider message was not preserved: %v", err)
				}
			}
			var rateLimit *RateLimitError
			gotRateLimit := errors.As(err, &rateLimit)
			if gotRateLimit != tt.wantRate {
				t.Errorf("rate-limit classification: got %v, want %v", err, tt.wantRate)
			}
			if tt.wantRate && gotRateLimit && rateLimit.RetryAfter.Seconds() != 13 {
				t.Errorf("got retry delay %s, want 13s", rateLimit.RetryAfter)
			}
			if tt.wantTransient && gotRateLimit {
				t.Error("transient errors must not be classified as rate limits")
			}
			if errors.Is(err, ErrInvalidRequest) != tt.wantInvalid {
				t.Errorf("invalid-request classification: got %v", err)
			}
		})
	}
}

func TestGeminiUnknownModelIsRefused(t *testing.T) {
	req := geminiRequest()
	req.Model = "gemini-unknown"
	if _, err := NewGemini("key", "http://127.0.0.1:1").Complete(context.Background(), req); err == nil {
		t.Error("a model without a price must be refused")
	}
}

func TestGeminiInvalidUsageIsRejected(t *testing.T) {
	_, err := geminiUsage(geminiUsageMetadata{PromptTokenCount: 1, CachedContentTokenCount: 2})
	if err == nil {
		t.Fatal("expected invalid usage metadata to be rejected")
	}
}

func TestGeminiPriceCanReserveReviewBudget(t *testing.T) {
	price, err := PriceOf("gemini-3.8-flash")
	if err != nil {
		t.Fatal(err)
	}
	if got := price.EstimateMicro(1000, 1000); got != 4500 {
		t.Errorf("got estimate %d micro-dollars, want 4500", got)
	}
}
