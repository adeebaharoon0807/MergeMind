package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
)

// responseStore keeps the model's answers while a run is in progress.
type responseStore interface {
	RunResponse(ctx context.Context, runID int64, key string) (json.RawMessage, error)
	SaveRunResponse(ctx context.Context, runID int64, key string, response json.RawMessage) error
}

// ResumableClient remembers each answer until its run ends, so a later attempt
// of the same run repeats only the requests that had not finished.
type ResumableClient struct {
	next  llm.Client
	store responseStore
	log   *slog.Logger
}

func NewResumableClient(next llm.Client, store responseStore, log *slog.Logger) *ResumableClient {
	return &ResumableClient{next: next, store: store, log: log}
}

func (c *ResumableClient) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	if req.RunID == 0 {
		return c.next.Complete(ctx, req)
	}

	key := requestKey(req)
	saved, err := c.store.RunResponse(ctx, req.RunID, key)
	if err == nil {
		return &llm.Response{JSON: saved, Model: req.Model, StopReason: "saved", Cached: true}, nil
	}
	if !errors.Is(err, repository.ErrNotFound) {
		return nil, fmt.Errorf("load saved model response: %w", err)
	}

	resp, err := c.next.Complete(ctx, req)
	if err != nil {
		return nil, err
	}

	// Keep an answer that arrived just as the attempt ended.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := c.store.SaveRunResponse(saveCtx, req.RunID, key, resp.JSON); err != nil {
		c.log.Warn("could not save a model response; a retry will request it again", "run_id", req.RunID, "error", err)
	}
	return resp, nil
}

// requestKey identifies a request by everything that shapes its answer.
func requestKey(req llm.Request) string {
	h := sha256.New()
	for _, part := range []string{req.Model, req.Effort, fmt.Sprint(req.MaxTokens), req.System, req.User, string(req.Schema)} {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}
