package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	groqAPIURL           = "https://api.groq.com/openai/v1"
	maxGroqBodyBytes     = 8 << 20
	maxGroqRetries       = 2
	maxGroqRetryWait     = 2 * time.Minute
	defaultGroqTPMBudget = 7000
	defaultGroqDailyWait = time.Hour
)

// Groq calls Groq's OpenAI-compatible Chat Completions API.
type Groq struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	requests   chan struct{}
	tokenLimit *groqTokenLimiter
	maxRetries int
	sleep      func(context.Context, time.Duration) error
	backoff    func(int) time.Duration
}

// NewGroq returns a client. An empty baseURL uses Groq's public API.
func NewGroq(apiKey, baseURL string) *Groq {
	return NewGroqWithTPMBudget(apiKey, baseURL, defaultGroqTPMBudget)
}

// NewGroqWithTPMBudget returns a client with a shared per-minute token budget.
func NewGroqWithTPMBudget(apiKey, baseURL string, tokensPerMinute int) *Groq {
	if baseURL == "" {
		baseURL = groqAPIURL
	}
	if tokensPerMinute <= 0 {
		tokensPerMinute = defaultGroqTPMBudget
	}
	if tokensPerMinute >= 8000 {
		tokensPerMinute = 7999
	}

	return &Groq{
		apiKey:     apiKey,
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{Timeout: requestTimeout},
		requests:   make(chan struct{}, 1),
		tokenLimit: newGroqTokenLimiter(tokensPerMinute),
		maxRetries: maxGroqRetries,
		sleep:      sleepContext,
		backoff:    exponentialBackoff,
	}
}

func (g *Groq) Complete(ctx context.Context, req Request) (*Response, error) {
	price, err := PriceOf(req.Model)
	if err != nil {
		return nil, err
	}

	body, err := groqRequestBody(req, false)
	if err != nil {
		return nil, fmt.Errorf("llm: encode Groq request: %w", err)
	}

	start := time.Now()
	var httpResp *http.Response
	var responseBody []byte
	var reservationID uint64
	jsonObjectFallback := false
	validationRetryAttempt := 0
	retryAttempt := 0
	for {
		httpResp, responseBody, reservationID, err = g.request(ctx, body, estimateGroqRequestTokens(req, jsonObjectFallback))
		if err != nil {
			return nil, err
		}
		if httpResp.StatusCode >= http.StatusOK && httpResp.StatusCode < http.StatusMultipleChoices {
			break
		}

		apiErr := classifyGroq(httpResp, responseBody, g.apiKey)
		var validationErr *GroqJSONValidationError
		if !jsonObjectFallback && errors.As(apiErr, &validationErr) {
			jsonObjectFallback = true
			body, err = groqRequestBody(req, true)
			if err != nil {
				return nil, fmt.Errorf("llm: encode Groq JSON-mode fallback: %w", err)
			}
			continue
		}
		if jsonObjectFallback && errors.As(apiErr, &validationErr) && validationRetryAttempt < g.maxRetries {
			delay := g.backoff(validationRetryAttempt)
			if err := g.sleep(ctx, delay); err != nil {
				return nil, err
			}
			validationRetryAttempt++
			continue
		}
		if retryAttempt < g.maxRetries && groqRetryable(apiErr) {
			delay := groqRetryDelay(apiErr, g.backoff(retryAttempt))
			if err := g.sleep(ctx, delay); err != nil {
				return nil, err
			}
			retryAttempt++
			continue
		}
		setGroqRetryAfter(apiErr, groqRetryDelay(apiErr, g.backoff(retryAttempt)))
		return nil, apiErr
	}

	var apiResp groqCompletionResponse
	if err := json.Unmarshal(responseBody, &apiResp); err != nil {
		return nil, fmt.Errorf("llm: decode Groq response: %w", err)
	}
	if apiResp.Usage == nil {
		return nil, errors.New("llm: Groq response omitted usage metadata")
	}
	cachedTokens := apiResp.Usage.PromptTokensDetails.CachedTokens
	if apiResp.Usage.PromptTokens < 0 || apiResp.Usage.CompletionTokens < 0 ||
		cachedTokens < 0 || cachedTokens > apiResp.Usage.PromptTokens {
		return nil, errors.New("llm: Groq response contained invalid usage metadata")
	}
	g.tokenLimit.update(reservationID, int(apiResp.Usage.PromptTokens+apiResp.Usage.CompletionTokens))

	model := apiResp.Model
	if model == "" {
		model = req.Model
	}
	if answeredPrice, err := PriceOf(model); err == nil {
		price = answeredPrice
	}

	usage := Usage{
		InputTokens:     apiResp.Usage.PromptTokens - cachedTokens,
		OutputTokens:    apiResp.Usage.CompletionTokens,
		CacheReadTokens: cachedTokens,
	}
	resp := &Response{
		Model:     model,
		Usage:     usage,
		CostMicro: price.CostMicro(usage),
		Latency:   time.Since(start),
		RequestID: httpResp.Header.Get("x-request-id"),
	}
	if resp.RequestID == "" {
		resp.RequestID = apiResp.ID
	}
	if len(apiResp.Choices) == 0 {
		return nil, &IncompleteError{Response: resp, Reason: "no choice returned"}
	}

	choice := apiResp.Choices[0]
	resp.StopReason = choice.FinishReason
	if choice.Message.Refusal != "" {
		return nil, &IncompleteError{Response: resp, Reason: "refused"}
	}
	if choice.FinishReason != "stop" {
		reason := choice.FinishReason
		if reason == "" {
			reason = "unspecified"
		}
		return nil, &IncompleteError{Response: resp, Reason: "generation stopped: " + reason}
	}
	if choice.Message.Content == nil || !json.Valid([]byte(*choice.Message.Content)) {
		return nil, &IncompleteError{Response: resp, Reason: "output is not valid JSON", InvalidOutput: true}
	}
	resp.JSON = json.RawMessage(*choice.Message.Content)

	return resp, nil
}

func groqRequestBody(req Request, jsonObjectMode bool) ([]byte, error) {
	system := req.System
	responseFormat := groqResponseFormat{
		Type: "json_schema",
		JSONSchema: &groqJSONSchema{
			Name:   "mergemind_review",
			Strict: true,
			Schema: req.Schema,
		},
	}
	if jsonObjectMode {
		system += "\n\nReturn only one JSON object matching this schema:\n" + string(req.Schema)
		responseFormat = groqResponseFormat{Type: "json_object"}
	}
	return json.Marshal(groqCompletionRequest{
		Model: req.Model,
		Messages: []groqMessage{
			{Role: "system", Content: system},
			{Role: "user", Content: req.User},
		},
		MaxCompletionTokens: req.MaxTokens,
		ReasoningEffort:     req.Effort,
		ResponseFormat:      responseFormat,
	})
}

func estimateGroqRequestTokens(req Request, jsonObjectMode bool) int {
	system := req.System
	schema := string(req.Schema)
	if jsonObjectMode {
		system += "\n\nReturn only one JSON object matching this schema:\n" + string(req.Schema)
		schema = ""
	}
	return EstimateRequestTokens(req.MaxTokens, system, req.User, schema)
}

func (g *Groq) request(ctx context.Context, body []byte, tokens int) (*http.Response, []byte, uint64, error) {
	reservationID, err := g.tokenLimit.reserve(ctx, tokens)
	if err != nil {
		return nil, nil, 0, err
	}
	select {
	case g.requests <- struct{}{}:
	case <-ctx.Done():
		g.tokenLimit.cancel(reservationID)
		return nil, nil, 0, ctx.Err()
	}
	defer func() { <-g.requests }()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		g.tokenLimit.cancel(reservationID)
		return nil, nil, 0, fmt.Errorf("llm: create Groq request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+g.apiKey)
	g.tokenLimit.markSent(reservationID)

	httpResp, err := g.httpClient.Do(httpReq)
	if err != nil {
		return nil, nil, reservationID, fmt.Errorf("llm: Groq request failed: %w", err)
	}
	defer httpResp.Body.Close()
	g.tokenLimit.observe(httpResp.Header)
	responseBody, err := io.ReadAll(io.LimitReader(httpResp.Body, maxGroqBodyBytes))
	if err != nil {
		return nil, nil, reservationID, fmt.Errorf("llm: read Groq response (%s): %w", httpResp.Status, err)
	}
	return httpResp, responseBody, reservationID, nil
}

func groqRetryable(err error) bool {
	var rateLimit *RateLimitError
	if errors.As(err, &rateLimit) {
		return true
	}
	var transient *TransientError
	return errors.As(err, &transient)
}

func groqRetryDelay(err error, fallback time.Duration) time.Duration {
	var rateLimit *RateLimitError
	if errors.As(err, &rateLimit) && rateLimit.RetryAfter > 0 {
		return min(rateLimit.RetryAfter, maxGroqRetryWait)
	}
	var transient *TransientError
	if errors.As(err, &transient) && transient.RetryAfter > 0 {
		return min(transient.RetryAfter, maxGroqRetryWait)
	}
	if fallback <= 0 {
		fallback = time.Second
	}
	return min(fallback, maxGroqRetryWait)
}

func setGroqRetryAfter(err error, delay time.Duration) {
	if delay <= 0 {
		return
	}
	var rateLimit *RateLimitError
	if errors.As(err, &rateLimit) && rateLimit.RetryAfter <= 0 {
		rateLimit.RetryAfter = delay
	}
	var transient *TransientError
	if errors.As(err, &transient) && transient.RetryAfter <= 0 {
		transient.RetryAfter = delay
	}
}

type groqCompletionRequest struct {
	Model               string             `json:"model"`
	Messages            []groqMessage      `json:"messages"`
	MaxCompletionTokens int64              `json:"max_completion_tokens"`
	ReasoningEffort     string             `json:"reasoning_effort,omitempty"`
	ResponseFormat      groqResponseFormat `json:"response_format"`
}

type groqMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type groqResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema *groqJSONSchema `json:"json_schema,omitempty"`
}

type groqJSONSchema struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict"`
	Schema json.RawMessage `json:"schema"`
}

type groqCompletionResponse struct {
	ID      string       `json:"id"`
	Model   string       `json:"model"`
	Choices []groqChoice `json:"choices"`
	Usage   *groqUsage   `json:"usage"`
}

type groqChoice struct {
	Message      groqResponseMessage `json:"message"`
	FinishReason string              `json:"finish_reason"`
}

type groqResponseMessage struct {
	Content *string `json:"content"`
	Refusal string  `json:"refusal"`
}

type groqUsage struct {
	PromptTokens        int64                   `json:"prompt_tokens"`
	CompletionTokens    int64                   `json:"completion_tokens"`
	PromptTokensDetails groqPromptTokensDetails `json:"prompt_tokens_details"`
}

type groqPromptTokensDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

type groqAPIError struct {
	FailedGeneration string `json:"failed_generation"`
	Error            struct {
		Message          string `json:"message"`
		FailedGeneration string `json:"failed_generation"`
	} `json:"error"`
}

// GroqJSONValidationError reports validation diagnostics without exposing the
// generated text, which may contain sensitive repository content.
type GroqJSONValidationError struct {
	Err                       error
	FailedGenerationBytes     int
	FailedGenerationValidJSON bool
}

func (e *GroqJSONValidationError) Error() string {
	return fmt.Sprintf("%v (failed_generation omitted: %d bytes; valid JSON: %t)",
		e.Err, e.FailedGenerationBytes, e.FailedGenerationValidJSON)
}

func (e *GroqJSONValidationError) Unwrap() error { return e.Err }

func classifyGroq(resp *http.Response, body []byte, apiKey string) error {
	var apiErr groqAPIError
	_ = json.Unmarshal(body, &apiErr)
	providerMessage := strings.TrimSpace(apiErr.Error.Message)
	if apiKey != "" {
		providerMessage = strings.ReplaceAll(providerMessage, apiKey, "[redacted]")
	}
	message := "Groq API returned " + resp.Status
	if providerMessage != "" {
		message += ": " + providerMessage
	}
	statusErr := errors.New(message)

	switch resp.StatusCode {
	case http.StatusBadRequest:
		invalid := fmt.Errorf("%w: %v", ErrInvalidRequest, statusErr)
		generation := apiErr.FailedGeneration
		if generation == "" {
			generation = apiErr.Error.FailedGeneration
		}
		if generation != "" || strings.Contains(strings.ToLower(providerMessage), "validate json") {
			return &GroqJSONValidationError{
				Err:                       fmt.Errorf("%w: Groq API returned %s: JSON validation failed", ErrInvalidRequest, resp.Status),
				FailedGenerationBytes:     len(generation),
				FailedGenerationValidJSON: json.Valid([]byte(generation)),
			}
		}
		return invalid
	case http.StatusNotFound, http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %v", ErrInvalidRequest, statusErr)
	case http.StatusTooManyRequests:
		// Groq names the limit, such as "tokens per day (TPD)". Waiting out a
		// daily limit inside a request would only fail the rest of the review.
		if strings.Contains(strings.ToLower(providerMessage), "per day") {
			wait := groqRetryAfter(resp)
			if wait <= 0 {
				wait = defaultGroqDailyWait
			}
			return &DailyQuotaError{ResetAt: time.Now().Add(max(wait, time.Minute))}
		}
		return &RateLimitError{RetryAfter: groqRetryAfter(resp), Err: statusErr}
	case http.StatusRequestTimeout:
		return &TransientError{StatusCode: resp.StatusCode, RetryAfter: groqRetryAfter(resp), Err: statusErr}
	}
	if resp.StatusCode >= http.StatusInternalServerError && resp.StatusCode <= 599 {
		return &TransientError{StatusCode: resp.StatusCode, RetryAfter: groqRetryAfter(resp), Err: statusErr}
	}

	return fmt.Errorf("llm: %w", statusErr)
}

func groqRetryAfter(resp *http.Response) time.Duration {
	raw := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil && seconds > 0 {
		return time.Duration(seconds * float64(time.Second))
	}
	if at, err := http.ParseTime(raw); err == nil && at.After(time.Now()) {
		return time.Until(at)
	}
	return 0
}
