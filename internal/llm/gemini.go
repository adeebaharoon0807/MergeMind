package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	geminiAPIURL       = "https://generativelanguage.googleapis.com/v1beta"
	maxGeminiBodyBytes = 8 << 20
)

// Gemini calls Google's GenerateContent API with structured JSON output.
type Gemini struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
}

// NewGemini returns a client. An empty baseURL uses Google's public API.
func NewGemini(apiKey, baseURL string) *Gemini {
	if baseURL == "" {
		baseURL = geminiAPIURL
	}

	return &Gemini{
		apiKey:     apiKey,
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: &http.Client{Timeout: requestTimeout},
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
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("llm: create Gemini request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", g.apiKey)

	start := time.Now()
	httpResp, err := g.httpClient.Do(httpReq)
	latency := time.Since(start)
	if err != nil {
		return nil, fmt.Errorf("llm: Gemini request failed: %w", err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices {
		return nil, classifyGemini(httpResp)
	}

	var apiResp geminiGenerateResponse
	if err := json.NewDecoder(io.LimitReader(httpResp.Body, maxGeminiBodyBytes)).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("llm: decode Gemini response: %w", err)
	}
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
		Latency:   latency,
		RequestID: httpResp.Header.Get("x-goog-request-id"),
	}
	if resp.RequestID == "" {
		resp.RequestID = httpResp.Header.Get("x-request-id")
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

func classifyGemini(resp *http.Response) error {
	statusErr := fmt.Errorf("Gemini API returned %s", resp.Status)
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
		return &RateLimitError{RetryAfter: retryAfter(resp), Err: statusErr}
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %v", ErrInvalidRequest, statusErr)
	default:
		return fmt.Errorf("llm: %w", statusErr)
	}
}
