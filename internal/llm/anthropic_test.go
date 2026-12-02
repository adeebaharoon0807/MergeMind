package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

var schema = json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`)

func message(stop, text string) string {
	b, _ := json.Marshal(map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5",
		"content":     []map[string]any{{"type": "text", "text": text}},
		"stop_reason": stop,
		"usage": map[string]any{
			"input_tokens": 1000, "output_tokens": 200,
			"cache_read_input_tokens": 3000, "cache_creation_input_tokens": 500,
		},
	})
	return string(b)
}

func serve(t *testing.T, handler http.HandlerFunc) *Anthropic {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewAnthropic("test-key", srv.URL)
}

func request() Request {
	return Request{Model: "claude-opus-5-5", System: "sys", User: "diff", Schema: schema, MaxTokens: 1000, Effort: "high"}
}

func TestCompleteSendsStructuredRequest(t *testing.T) {
	var body map[string]any
	var beta string
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		beta = r.Header.Get("anthropic-beta")
		w.Header().Set("request-id", "req_123")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(message("end_turn", `{"ok":true}`)))
	})

	resp, err := client.Complete(context.Background(), request())
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.JSON) != `{"ok":true}` || resp.RequestID != "req_123" || resp.Model != "claude-opus-5-5" {
		t.Errorf("unexpected response %+v", resp)
	}
	// 1000*4 + 200*20 + 3000*0.2 + 500*5 = 11100 micro-dollars.
	if resp.CostMicro != 11_100 {
		t.Errorf("got cost %d, want 11100", resp.CostMicro)
	}
	if resp.Usage.CacheReadTokens != 3000 || resp.Usage.CacheWriteTokens != 500 {
		t.Errorf("unexpected usage %+v", resp.Usage)
	}

	if !strings.Contains(beta, "server-side-fallback-2026-07-01") || body["fallbacks"] != "default" {
		t.Errorf("fallbacks not requested: beta=%q fallbacks=%v", beta, body["fallbacks"])
	}
	cfg, _ := body["output_config"].(map[string]any)
	format, _ := cfg["format"].(map[string]any)
	if cfg["effort"] != "high" || format["type"] != "json_schema" || format["schema"] == nil {
		t.Errorf("unexpected output_config %v", cfg)
	}
	system, _ := body["system"].([]any)
	if len(system) != 1 || system[0].(map[string]any)["cache_control"] == nil {
		t.Errorf("system prompt is not cached: %v", body["system"])
	}
	if _, ok := body["thinking"]; ok {
		t.Error("thinking must be left to the model default")
	}
}

func TestIncompleteResponses(t *testing.T) {
	tests := map[string]struct{ stop, text, reason string }{
		"refusal":   {"refusal", "", "refused"},
		"truncated": {"max_tokens", `{"ok":`, "cut off"},
		"not json":  {"end_turn", "sorry", "not valid JSON"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			client := serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(message(tt.stop, tt.text)))
			})
			_, err := client.Complete(context.Background(), request())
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

func TestErrorClassification(t *testing.T) {
	var calls atomic.Int32
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("retry-after", "0") // keep the SDK's own retries fast
		w.WriteHeader(529)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`))
	})
	_, err := client.Complete(context.Background(), request())
	var rl *RateLimitError
	if !errors.As(err, &rl) || rl.RetryAfter != defaultRetryAfter {
		t.Errorf("got %v, want a rate limit error", err)
	}
	if n := calls.Load(); n != sdkRetries+1 {
		t.Errorf("got %d attempts, want %d", n, sdkRetries+1)
	}

	client = serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`))
	})
	if _, err := client.Complete(context.Background(), request()); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("got %v, want ErrInvalidRequest", err)
	}
}

func TestUnknownModelIsRefused(t *testing.T) {
	req := request()
	req.Model = "claude-imaginary"
	if _, err := NewAnthropic("k", "http://127.0.0.1:1").Complete(context.Background(), req); err == nil {
		t.Error("a model without a price must be refused")
	}
}

func TestPricing(t *testing.T) {
	p, err := PriceOf("claude-sonnet-5-5")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.CostMicro(Usage{InputTokens: 1_000_000}); got != 2_000_000 {
		t.Errorf("1M input tokens cost %d micro-dollars, want 2000000", got)
	}
	if got := p.EstimateMicro(1000, 1000); got != 1000*2.5+1000*10 {
		t.Errorf("unexpected estimate %d", got)
	}
}
