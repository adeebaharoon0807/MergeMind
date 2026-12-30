package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "time/tzdata"
)

const (
	geminiAPIURL       = "https://generativelanguage.googleapis.com/v1beta"
	maxGeminiBodyBytes = 8 << 20
	maxGeminiRPM       = 3
	maxGeminiRPD       = 20
	maxGeminiRetryWait = 5 * time.Minute
)

type GeminiOptions struct {
	RequestsPerMinute int
	RequestsPerDay    int
	MaxRetries        int
	Log               *slog.Logger
}

// Gemini calls Google's GenerateContent API with structured JSON output.
type Gemini struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	limiter    *geminiLimiter
	maxRetries int
	sleep      func(context.Context, time.Duration) error
	log        *slog.Logger
}

// NewGemini returns a client. An empty baseURL uses Google's public API.
func NewGemini(apiKey, baseURL string) *Gemini {
	return NewGeminiWithOptions(apiKey, baseURL, GeminiOptions{
		RequestsPerMinute: maxGeminiRPM,
		RequestsPerDay:    maxGeminiRPD,
		MaxRetries:        2,
	})
}

// NewGeminiWithOptions configures per-process quotas. Concurrency is fixed at
// one so multiple reviews share the same request budget safely.
func NewGeminiWithOptions(apiKey, baseURL string, options GeminiOptions) *Gemini {
	if baseURL == "" {
		baseURL = geminiAPIURL
	}
	if options.RequestsPerMinute <= 0 {
		options.RequestsPerMinute = maxGeminiRPM
	}
	options.RequestsPerMinute = min(options.RequestsPerMinute, maxGeminiRPM)
	if options.RequestsPerDay <= 0 {
		options.RequestsPerDay = maxGeminiRPD
	}
	options.RequestsPerDay = min(options.RequestsPerDay, maxGeminiRPD)
	if options.MaxRetries < 0 {
		options.MaxRetries = 2
	}
	options.MaxRetries = min(options.MaxRetries, 2)

	return &Gemini{
		apiKey:     apiKey,
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{Timeout: requestTimeout},
		limiter:    newGeminiLimiter(options.RequestsPerMinute, options.RequestsPerDay),
		maxRetries: options.MaxRetries,
		sleep:      sleepContext,
		log:        options.Log,
	}
}

func (g *Gemini) Complete(ctx context.Context, req Request) (*Response, error) {
	price, err := PriceOf(req.Model)
	if err != nil {
		return nil, err
	}

	body, err := json.Marshal(geminiGenerateRequest{
		SystemInstruction: geminiContent{Parts: []geminiPart{{Text: req.System}}},
		Contents:          []geminiContent{{Role: "user", Parts: []geminiPart{{Text: req.User}}}},
		GenerationConfig: geminiGenerationConfig{
			MaxOutputTokens:    req.MaxTokens,
			ResponseMIMEType:   "application/json",
			ResponseJSONSchema: req.Schema,
			ThinkingConfig:     geminiThinkingConfig{ThinkingLevel: strings.ToUpper(req.Effort)},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("llm: encode Gemini request: %w", err)
	}

	endpoint := g.baseURL + "/models/" + url.PathEscape(req.Model) + ":generateContent"

	start := time.Now()
	fields := []any{"model", req.Model, "stage", req.Stage}
	if req.RunID != 0 {
		fields = append(fields, "run_id", req.RunID)
	}
	if req.BatchIndex > 0 {
		fields = append(fields, "batch_index", req.BatchIndex, "batch_count", req.BatchCount)
	}
	for attempt := 0; ; attempt++ {
		waitStarted := time.Now()
		if g.log != nil {
			g.log.Debug("Gemini limiter wait started", fields...)
		}
		release, err := g.limiter.acquire(ctx)
		if g.log != nil {
			g.log.Debug("Gemini limiter wait completed", append(fields, "duration", time.Since(waitStarted))...)
		}
		if err != nil {
			return nil, err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			release()
			return nil, fmt.Errorf("llm: create Gemini request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("x-goog-api-key", g.apiKey)
		requestStarted := time.Now()
		if g.log != nil {
			g.log.Info("Gemini HTTP request started", append(fields, "attempt", attempt+1)...)
		}
		httpResp, requestErr := g.httpClient.Do(httpReq)
		release()
		if requestErr != nil {
			if g.log != nil {
				g.log.Warn("Gemini HTTP request failed", append(fields,
					"attempt", attempt+1, "duration", time.Since(requestStarted), "error", requestErr)...)
			}
			return nil, fmt.Errorf("llm: Gemini request failed: %w", requestErr)
		}

		if httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices {
			status := httpResp.StatusCode
			requestID := geminiRequestID(httpResp)
			errorBody, readErr := io.ReadAll(io.LimitReader(httpResp.Body, maxGeminiBodyBytes))
			_ = httpResp.Body.Close()
			if readErr != nil {
				return nil, fmt.Errorf("llm: read Gemini error response (%s): %w", httpResp.Status, readErr)
			}
			apiErr := classifyGemini(httpResp, errorBody, time.Now(), g.apiKey)
			var transient *TransientError
			if errors.As(apiErr, &transient) {
				transient.RetryAfter = min(transient.RetryAfter, maxGeminiRetryWait)
			}
			if g.log != nil {
				g.log.Warn("Gemini HTTP response failed", append(fields,
					"attempt", attempt+1, "http_status", status, "request_id", requestID,
					"duration", time.Since(requestStarted), "error", apiErr)...)
			}
			var dailyQuota *DailyQuotaError
			if errors.As(apiErr, &dailyQuota) {
				g.limiter.blockDaily(dailyQuota.ResetAt)
				return nil, dailyQuota
			}

			var rateLimit *RateLimitError
			if errors.As(apiErr, &rateLimit) {
				if rateLimit.RetryAfter <= 0 {
					rateLimit.RetryAfter = exponentialBackoff(attempt)
				}
				rateLimit.RetryAfter = min(rateLimit.RetryAfter, maxGeminiRetryWait)
				g.limiter.blockFor(rateLimit.RetryAfter)
				if attempt < g.maxRetries {
					continue
				}
			}
			return nil, apiErr
		}

		if g.log != nil {
			g.log.Info("Gemini HTTP response received", append(fields,
				"attempt", attempt+1, "http_status", httpResp.StatusCode,
				"request_id", geminiRequestID(httpResp), "duration", time.Since(requestStarted))...)
		}
		var apiResp geminiGenerateResponse
		if err := json.NewDecoder(io.LimitReader(httpResp.Body, maxGeminiBodyBytes)).Decode(&apiResp); err != nil {
			_ = httpResp.Body.Close()
			return nil, fmt.Errorf("llm: decode Gemini response: %w", err)
		}
		_ = httpResp.Body.Close()
		if apiResp.UsageMetadata == nil {
			return nil, errors.New("llm: Gemini response omitted usage metadata")
		}

		usage, err := geminiUsage(*apiResp.UsageMetadata)
		if err != nil {
			return nil, err
		}
		model := apiResp.ModelVersion
		if model == "" {
			model = req.Model
		}
		if answeredPrice, err := PriceOf(model); err == nil {
			price = answeredPrice
		}

		resp := &Response{
			Model:     model,
			Usage:     usage,
			CostMicro: price.CostMicro(usage),
			Latency:   time.Since(start),
			RequestID: geminiRequestID(httpResp),
		}
		if resp.RequestID == "" {
			resp.RequestID = apiResp.ResponseID
		}

		if len(apiResp.Candidates) == 0 {
			resp.StopReason = apiResp.PromptFeedback.BlockReason
			reason := resp.StopReason
			if reason == "" {
				reason = "no candidate returned"
			}
			return nil, &IncompleteError{Response: resp, Reason: reason}
		}

		candidate := apiResp.Candidates[0]
		resp.StopReason = candidate.FinishReason
		if candidate.FinishReason != "STOP" {
			reason := candidate.FinishReason
			if reason == "" {
				reason = "unspecified"
			}
			return nil, &IncompleteError{Response: resp, Reason: "generation stopped: " + reason}
		}

		var text strings.Builder
		for _, part := range candidate.Content.Parts {
			if !part.Thought {
				text.WriteString(part.Text)
			}
		}
		if !json.Valid([]byte(text.String())) {
			return nil, &IncompleteError{Response: resp, Reason: "output is not valid JSON"}
		}
		resp.JSON = json.RawMessage(text.String())

		return resp, nil
	}
}

func geminiRequestID(resp *http.Response) string {
	if id := resp.Header.Get("x-goog-request-id"); id != "" {
		return id
	}
	return resp.Header.Get("x-request-id")
}

type geminiGenerateRequest struct {
	SystemInstruction geminiContent          `json:"systemInstruction"`
	Contents          []geminiContent        `json:"contents"`
	GenerationConfig  geminiGenerationConfig `json:"generationConfig"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text    string `json:"text"`
	Thought bool   `json:"thought,omitempty"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens    int64                `json:"maxOutputTokens"`
	ResponseMIMEType   string               `json:"responseMimeType"`
	ResponseJSONSchema json.RawMessage      `json:"responseJsonSchema"`
	ThinkingConfig     geminiThinkingConfig `json:"thinkingConfig"`
}

type geminiThinkingConfig struct {
	ThinkingLevel string `json:"thinkingLevel"`
}

type geminiGenerateResponse struct {
	Candidates     []geminiCandidate    `json:"candidates"`
	PromptFeedback geminiPromptFeedback `json:"promptFeedback"`
	UsageMetadata  *geminiUsageMetadata `json:"usageMetadata"`
	ModelVersion   string               `json:"modelVersion"`
	ResponseID     string               `json:"responseId"`
}

type geminiCandidate struct {
	Content      geminiContent `json:"content"`
	FinishReason string        `json:"finishReason"`
}

type geminiPromptFeedback struct {
	BlockReason string `json:"blockReason"`
}

type geminiUsageMetadata struct {
	PromptTokenCount        int64 `json:"promptTokenCount"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
}

type geminiAPIError struct {
	Error struct {
		Message string `json:"message"`
		Details []struct {
			Type       string `json:"@type"`
			RetryDelay string `json:"retryDelay"`
			Violations []struct {
				QuotaMetric string `json:"quotaMetric"`
				QuotaID     string `json:"quotaId"`
				Description string `json:"description"`
			} `json:"violations"`
			Metadata map[string]string `json:"metadata"`
		} `json:"details"`
	} `json:"error"`
}

func geminiUsage(metadata geminiUsageMetadata) (Usage, error) {
	if metadata.PromptTokenCount < 0 || metadata.CachedContentTokenCount < 0 ||
		metadata.CachedContentTokenCount > metadata.PromptTokenCount ||
		metadata.CandidatesTokenCount < 0 || metadata.ThoughtsTokenCount < 0 {
		return Usage{}, errors.New("llm: Gemini response contained invalid usage metadata")
	}

	return Usage{
		InputTokens:     metadata.PromptTokenCount - metadata.CachedContentTokenCount,
		CacheReadTokens: metadata.CachedContentTokenCount,
		OutputTokens:    metadata.CandidatesTokenCount + metadata.ThoughtsTokenCount,
	}, nil
}

func classifyGemini(resp *http.Response, body []byte, now time.Time, apiKey string) error {
	var apiErr geminiAPIError
	_ = json.Unmarshal(body, &apiErr)
	providerMessage := strings.TrimSpace(apiErr.Error.Message)
	if apiKey != "" {
		providerMessage = strings.ReplaceAll(providerMessage, apiKey, "[redacted]")
	}
	message := "Gemini API returned " + resp.Status
	if providerMessage != "" {
		message += ": " + providerMessage
	}
	statusErr := errors.New(message)

	if resp.StatusCode == http.StatusTooManyRequests && isDailyQuotaError(apiErr) {
		resetAt, err := nextGeminiDailyReset(now)
		if err != nil {
			return fmt.Errorf("llm: determine Gemini daily quota reset: %w", err)
		}
		if delay := geminiRetryAfter(resp, apiErr, now); delay > 0 && now.Add(delay).After(resetAt) {
			resetAt = now.Add(delay)
		}
		return &DailyQuotaError{ResetAt: resetAt}
	}

	retryAfter := geminiRetryAfter(resp, apiErr, now)
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %v", ErrInvalidRequest, statusErr)
	case http.StatusRequestTimeout:
		return &TransientError{StatusCode: resp.StatusCode, RetryAfter: retryAfter, Err: statusErr}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return &RateLimitError{RetryAfter: retryAfter, Err: statusErr}
	}
	if resp.StatusCode >= http.StatusInternalServerError && resp.StatusCode <= 599 {
		return &TransientError{StatusCode: resp.StatusCode, RetryAfter: retryAfter, Err: statusErr}
	}

	return fmt.Errorf("llm: %w", statusErr)
}

type geminiLimiter struct {
	mu                sync.Mutex
	requestsPerMinute int
	requestsPerDay    int
	minuteWindow      time.Duration
	recentRequests    []time.Time
	quotaDay          string
	requestsToday     int
	dailyBlockedUntil time.Time
	throttleUntil     time.Time
	concurrency       chan struct{}
	now               func() time.Time
	sleep             func(context.Context, time.Duration) error
}

func newGeminiLimiter(requestsPerMinute, requestsPerDay int) *geminiLimiter {
	return &geminiLimiter{
		requestsPerMinute: requestsPerMinute,
		requestsPerDay:    requestsPerDay,
		minuteWindow:      time.Minute,
		concurrency:       make(chan struct{}, 1),
		now:               time.Now,
		sleep:             sleepContext,
	}
}

func (l *geminiLimiter) acquire(ctx context.Context) (func(), error) {
	select {
	case l.concurrency <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := sync.OnceFunc(func() { <-l.concurrency })

	for {
		now := l.now()
		day, resetAt, err := geminiQuotaDay(now)
		if err != nil {
			release()
			return nil, fmt.Errorf("llm: determine Gemini quota day: %w", err)
		}

		l.mu.Lock()
		if l.quotaDay != day {
			l.quotaDay = day
			l.requestsToday = 0
		}
		if l.dailyBlockedUntil.After(now) {
			resetAt = l.dailyBlockedUntil
			l.mu.Unlock()
			release()
			return nil, &DailyQuotaError{ResetAt: resetAt}
		}
		l.dailyBlockedUntil = time.Time{}
		if l.requestsToday >= l.requestsPerDay {
			l.dailyBlockedUntil = resetAt
			l.mu.Unlock()
			release()
			return nil, &DailyQuotaError{ResetAt: resetAt}
		}
		if l.throttleUntil.After(now) {
			wait := l.throttleUntil.Sub(now)
			l.mu.Unlock()
			if err := l.sleep(ctx, wait); err != nil {
				release()
				return nil, err
			}
			continue
		}

		cutoff := now.Add(-l.minuteWindow)
		kept := l.recentRequests[:0]
		for _, started := range l.recentRequests {
			if started.After(cutoff) {
				kept = append(kept, started)
			}
		}
		l.recentRequests = kept
		if len(l.recentRequests) >= l.requestsPerMinute {
			wait := l.recentRequests[0].Add(l.minuteWindow).Sub(now)
			l.mu.Unlock()
			if err := l.sleep(ctx, wait); err != nil {
				release()
				return nil, err
			}
			continue
		}

		l.recentRequests = append(l.recentRequests, now)
		l.requestsToday++
		l.mu.Unlock()
		return release, nil
	}
}

func (l *geminiLimiter) blockFor(delay time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	until := l.now().Add(delay)
	if until.After(l.throttleUntil) {
		l.throttleUntil = until
	}
}

func (l *geminiLimiter) blockDaily(until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if until.After(l.dailyBlockedUntil) {
		l.dailyBlockedUntil = until
	}
}

func geminiQuotaDay(now time.Time) (string, time.Time, error) {
	location, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return "", time.Time{}, err
	}
	local := now.In(location)
	resetAt := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, location)
	return local.Format("2006-01-02"), resetAt, nil
}

func nextGeminiDailyReset(now time.Time) (time.Time, error) {
	_, resetAt, err := geminiQuotaDay(now)
	return resetAt, err
}

func isDailyQuotaError(apiErr geminiAPIError) bool {
	message := strings.ToLower(apiErr.Error.Message)
	if strings.Contains(message, "daily quota") || strings.Contains(message, "requests per day") ||
		strings.Contains(message, "requests_per_day") {
		return true
	}
	for _, detail := range apiErr.Error.Details {
		values := []string{detail.Type}
		for _, violation := range detail.Violations {
			values = append(values, violation.QuotaMetric, violation.QuotaID, violation.Description)
		}
		for key, value := range detail.Metadata {
			values = append(values, key, value)
		}
		for _, value := range values {
			normalized := strings.ToLower(strings.ReplaceAll(value, "_", ""))
			if strings.Contains(normalized, "perday") || strings.Contains(normalized, "daily") {
				return true
			}
		}
	}

	return false
}

func geminiRetryAfter(resp *http.Response, apiErr geminiAPIError, now time.Time) time.Duration {
	var delay time.Duration
	if raw := strings.TrimSpace(resp.Header.Get("Retry-After")); raw != "" {
		if seconds, err := strconv.ParseFloat(raw, 64); err == nil && seconds > 0 {
			if seconds >= maxGeminiRetryWait.Seconds() {
				delay = maxGeminiRetryWait
			} else {
				delay = time.Duration(seconds * float64(time.Second))
			}
		} else if at, err := http.ParseTime(raw); err == nil && at.After(now) {
			delay = at.Sub(now)
		}
	}
	for _, detail := range apiErr.Error.Details {
		if detail.Type != "type.googleapis.com/google.rpc.RetryInfo" || detail.RetryDelay == "" {
			continue
		}
		if retryDelay, err := time.ParseDuration(detail.RetryDelay); err == nil && retryDelay > delay {
			delay = retryDelay
		}
	}

	return min(delay, maxGeminiRetryWait)
}

func exponentialBackoff(retry int) time.Duration {
	maxDelay := time.Second << min(retry, 6)
	minDelay := maxDelay / 2
	return minDelay + time.Duration(rand.Int63n(int64(maxDelay-minDelay)+1))
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
