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
	groqAPIURL       = "https://api.groq.com/openai/v1"
	maxGroqBodyBytes = 8 << 20
)

// Groq calls Groq's OpenAI-compatible Chat Completions API.
type Groq struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// NewGroq returns a client. An empty baseURL uses Groq's public API.
func NewGroq(apiKey, baseURL string) *Groq {
	if baseURL == "" {
		baseURL = groqAPIURL
	}

	return &Groq{
		apiKey:     apiKey,
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{Timeout: requestTimeout},
	}
}

func (g *Groq) Complete(ctx context.Context, req Request) (*Response, error) {
	price, err := PriceOf(req.Model)
	if err != nil {
		return nil, err
	}

	body, err := json.Marshal(groqCompletionRequest{
		Model: req.Model,
		Messages: []groqMessage{
			{Role: "system", Content: req.System},
			{Role: "user", Content: req.User},
		},
		MaxCompletionTokens: req.MaxTokens,
		ReasoningEffort:     req.Effort,
		ResponseFormat: groqResponseFormat{
			Type: "json_schema",
			JSONSchema: groqJSONSchema{
				Name:   "mergemind_review",
				Strict: true,
				Schema: req.Schema,
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("llm: encode Groq request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, g.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("llm: create Groq request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+g.apiKey)

	start := time.Now()
	httpResp, err := g.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("llm: Groq request failed: %w", err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices {
		errorBody, err := io.ReadAll(io.LimitReader(httpResp.Body, maxGroqBodyBytes))
		if err != nil {
			return nil, fmt.Errorf("llm: read Groq error response (%s): %w", httpResp.Status, err)
		}
		return nil, classifyGroq(httpResp, errorBody, g.apiKey)
	}

	var apiResp groqCompletionResponse
	if err := json.NewDecoder(io.LimitReader(httpResp.Body, maxGroqBodyBytes)).Decode(&apiResp); err != nil {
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
		return nil, &IncompleteError{Response: resp, Reason: "output is not valid JSON"}
	}
	resp.JSON = json.RawMessage(*choice.Message.Content)

	return resp, nil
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
	Type       string         `json:"type"`
	JSONSchema groqJSONSchema `json:"json_schema"`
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
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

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
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %v", ErrInvalidRequest, statusErr)
	case http.StatusTooManyRequests:
		retryAfter := groqRetryAfter(resp)
		if retryAfter <= 0 {
			retryAfter = defaultRetryAfter
		}
		return &RateLimitError{RetryAfter: retryAfter, Err: statusErr}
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
