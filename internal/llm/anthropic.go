package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

const (
	// Requests at high effort on a large batch can take several minutes.
	requestTimeout = 10 * time.Minute
	// The SDK retries 408, 409, 429, 5xx and connection errors itself.
	sdkRetries = 2
	// Used when an overloaded or rate-limited response gives no Retry-After.
	defaultRetryAfter = 30 * time.Second
)

// Anthropic calls Claude through the Messages API.
type Anthropic struct {
	client anthropic.Client
}

// NewAnthropic returns a client. An empty baseURL uses the public API.
func NewAnthropic(apiKey, baseURL string) *Anthropic {
	opts := []option.RequestOption{
		option.WithAPIKey(apiKey),
		option.WithMaxRetries(sdkRetries),
		option.WithRequestTimeout(requestTimeout),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}

	return &Anthropic{client: anthropic.NewClient(opts...)}
}

func (a *Anthropic) Complete(ctx context.Context, req Request) (*Response, error) {
	price, err := PriceOf(req.Model)
	if err != nil {
		return nil, err
	}

	params := anthropic.BetaMessageNewParams{
		Model:     req.Model,
		MaxTokens: req.MaxTokens,
		// The system prompt is identical for every request of a stage, so it
		// is cached. Prompts below the model's minimum size are simply not.
		System: []anthropic.BetaTextBlockParam{{
			Text:         req.System,
			CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		}},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(req.User)),
		},
		OutputConfig: anthropic.BetaOutputConfigParam{
			Effort: anthropic.BetaOutputConfigEffort(req.Effort),
			Format: anthropic.BetaJSONOutputFormatParam{Schema: req.Schema},
		},
		// A diff about security flaws can trip a safety classifier. With
		// fallbacks, a declined request is answered by another model in the
		// same call instead of failing.
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	}

	var httpResp *http.Response
	start := time.Now()
	msg, err := a.client.Beta.Messages.New(ctx, params, option.WithResponseInto(&httpResp))
	latency := time.Since(start)
	if err != nil {
		return nil, classify(err)
	}

	resp := &Response{
		Model:      msg.Model,
		StopReason: string(msg.StopReason),
		Latency:    latency,
		Usage: Usage{
			InputTokens:      msg.Usage.InputTokens,
			OutputTokens:     msg.Usage.OutputTokens,
			CacheReadTokens:  msg.Usage.CacheReadInputTokens,
			CacheWriteTokens: msg.Usage.CacheCreationInputTokens,
		},
	}
	if httpResp != nil {
		resp.RequestID = httpResp.Header.Get("request-id")
	}
	// Price by the model that answered; a fallback model may cost more.
	if answered, err := PriceOf(resp.Model); err == nil {
		price = answered
	}
	resp.CostMicro = price.CostMicro(resp.Usage)

	switch msg.StopReason {
	case anthropic.BetaStopReasonRefusal:
		reason := "refused"
		if msg.StopDetails.Category != "" {
			reason += " (" + string(msg.StopDetails.Category) + ")"
		}
		return nil, &IncompleteError{Response: resp, Reason: reason}
	case anthropic.BetaStopReasonMaxTokens, anthropic.BetaStopReasonModelContextWindowExceeded:
		return nil, &IncompleteError{Response: resp, Reason: "output was cut off: " + string(msg.StopReason)}
	}

	var text strings.Builder
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	if !json.Valid([]byte(text.String())) {
		return nil, &IncompleteError{Response: resp, Reason: "output is not valid JSON"}
	}
	resp.JSON = json.RawMessage(text.String())

	return resp, nil
}

// classify maps SDK errors, which arrive after the SDK's own retries, to the
// errors callers act on.
func classify(err error) error {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return fmt.Errorf("llm: %w", err)
	}

	switch {
	case apiErr.StatusCode == http.StatusTooManyRequests, apiErr.StatusCode == 529:
		return &RateLimitError{RetryAfter: retryAfter(apiErr.Response), Err: err}
	case apiErr.StatusCode == http.StatusBadRequest, apiErr.StatusCode == http.StatusNotFound,
		apiErr.StatusCode == http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}

	return fmt.Errorf("llm: %w", err)
}

func retryAfter(resp *http.Response) time.Duration {
	if resp == nil {
		return defaultRetryAfter
	}
	if secs, err := strconv.Atoi(resp.Header.Get("retry-after")); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}

	return defaultRetryAfter
}
