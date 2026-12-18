package llm

import (
	"fmt"
	"math"
)

// Price is in US dollars per million tokens, which equals micro-dollars per
// token.
type Price struct {
	Input, Output, CacheRead, CacheWrite float64
}

// Anthropic cache writes use the 5-minute TTL rate of 1.25x input. Gemini 3.8
// Flash uses the standard paid tier through 2026-12-31. Groq GPT-OSS 120B rates
// are $0.33/$0.17/$0.71 per million input/cached-input/output tokens.
// Update when prices change.
var prices = map[string]Price{
	"claude-fable-5-2":    {Input: 8, Output: 40, CacheRead: 0.20, CacheWrite: 10},
	"claude-opus-5-5":     {Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 5},
	"claude-opus-5":       {Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25},
	"claude-sonnet-5-5":   {Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 2.50},
	"claude-sonnet-5":     {Input: 2, Output: 10, CacheRead: 0.20, CacheWrite: 2.50},
	"claude-haiku-5-5":    {Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125},
	"gemini-3.8-flash":    {Input: 0.75, Output: 3.75, CacheRead: 0.075},
	"openai/gpt-oss-120b": {Input: 0.33, CacheRead: 0.17, Output: 0.71},
}

// PriceOf returns a model's price. Budgets cannot be enforced for a model
// without one, so callers should refuse it at startup.
func PriceOf(model string) (Price, error) {
	p, ok := prices[model]
	if !ok {
		return Price{}, fmt.Errorf("no price is known for model %q; add it to internal/llm/pricing.go", model)
	}
	return p, nil
}

// CostMicro returns what usage costs, rounded up to a whole micro-dollar.
func (p Price) CostMicro(u Usage) int64 {
	cost := float64(u.InputTokens)*p.Input +
		float64(u.OutputTokens)*p.Output +
		float64(u.CacheReadTokens)*p.CacheRead +
		float64(u.CacheWriteTokens)*p.CacheWrite
	return int64(math.Ceil(cost))
}

// EstimateMicro is the most a request of this size can cost, used to reserve
// budget before calling.
func (p Price) EstimateMicro(inputTokens, maxOutputTokens int64) int64 {
	// Assume every input token is a cache write, the most expensive case.
	return int64(math.Ceil(float64(inputTokens)*max(p.Input, p.CacheWrite) + float64(maxOutputTokens)*p.Output))
}
