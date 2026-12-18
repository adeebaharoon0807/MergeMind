package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/diff"
	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"golang.org/x/sync/errgroup"
)

const (
	StageReview = "review"
	StageVerify = "verify"

	// Findings checked in one verify request.
	verifyChunk = 25
	// Room for adaptive thinking plus the JSON answer.
	defaultMaxOutputTokens = 16_000
	// Requests sent at once for one run. Kept low so one large PR does not
	// use up the account's rate limit.
	defaultParallelism = 3
)

type EngineConfig struct {
	ReviewModel     string
	VerifyModel     string
	Effort          string
	MaxOutputTokens int64
	Parallelism     int
	Logger          *slog.Logger
}

// Engine turns batches of diffs into verified findings. It has no database or
// GitHub access, so it is tested with a fake model.
type Engine struct {
	llm llm.Client
	cfg EngineConfig
	log *slog.Logger
}

func NewEngine(client llm.Client, cfg EngineConfig) *Engine {
	if cfg.MaxOutputTokens == 0 {
		cfg.MaxOutputTokens = defaultMaxOutputTokens
	}
	if cfg.Parallelism == 0 {
		cfg.Parallelism = defaultParallelism
	}
	if cfg.VerifyModel == "" {
		cfg.VerifyModel = cfg.ReviewModel
	}

	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}

	return &Engine{llm: client, cfg: cfg, log: log}
}

// Recorder is told about every model response, including unusable ones, so
// their cost is saved. It may be called from several goroutines.
type Recorder func(stage string, resp *llm.Response) error

type Result struct {
	Summary  string
	Findings []models.Finding
	// Notes are problems worth telling the author, such as a part of the
	// change that could not be reviewed.
	Notes []string
}

// EstimateMicro is the most a run over these batches can cost.
func (e *Engine) EstimateMicro(batches []Batch) (int64, error) {
	reviewPrice, err := llm.PriceOf(e.cfg.ReviewModel)
	if err != nil {
		return 0, err
	}
	verifyPrice, err := llm.PriceOf(e.cfg.VerifyModel)
	if err != nil {
		return 0, err
	}

	system := int64(estimateTokens(reviewSystemPrompt))
	var total int64
	for _, b := range batches {
		input := int64(b.tokens()) + system
		total += reviewPrice.EstimateMicro(input, e.cfg.MaxOutputTokens)
		// Verification shows the diffs again, without full file content.
		total += verifyPrice.EstimateMicro(input, e.cfg.MaxOutputTokens)
	}

	return total, nil
}

// Run reviews the batches. prior holds fingerprints of findings already
// published on this pull request, which are not repeated.
func (e *Engine) Run(ctx context.Context, pr PRInfo, settings Settings, batches []Batch, prior map[string]bool, record Recorder) (*Result, error) {
	engineStarted := time.Now()
	e.log.Info("review engine started", "run_id", pr.RunID, "batches", len(batches), "model", e.cfg.ReviewModel)
	files := map[string]*FileInput{}
	for _, b := range batches {
		for _, f := range b.Files {
			files[f.Path] = f
		}
	}

	outputs := make([]*reviewOutput, len(batches))
	var notesMu sync.Mutex
	var notes []string
	note := func(s string) {
		notesMu.Lock()
		notes = append(notes, s)
		notesMu.Unlock()
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(e.cfg.Parallelism)
	for i, batch := range batches {
		g.Go(func() error {
			started := time.Now()
			e.log.Info("review batch started", "run_id", pr.RunID, "batch_index", i+1,
				"batch_count", len(batches), "files", len(batch.Files), "model", e.cfg.ReviewModel)
			var out reviewOutput
			ok, err := e.complete(gctx, StageReview, e.cfg.ReviewModel, reviewSystemPrompt,
				reviewPrompt(pr, settings, batch), reviewSchema, &out, record, pr.RunID, i+1, len(batches))
			if err != nil {
				e.log.Warn("review batch failed", "run_id", pr.RunID, "batch_index", i+1,
					"batch_count", len(batches), "model", e.cfg.ReviewModel, "duration", time.Since(started), "error", err)
				return err
			}
			if !ok {
				e.log.Warn("review batch completed without usable output", "run_id", pr.RunID, "batch_index", i+1,
					"batch_count", len(batches), "model", e.cfg.ReviewModel, "duration", time.Since(started))
				note(fmt.Sprintf("These files could not be reviewed: %s.", batchPaths(batch)))
				return nil
			}
			outputs[i] = &out
			e.log.Info("review batch completed", "run_id", pr.RunID, "batch_index", i+1,
				"batch_count", len(batches), "model", e.cfg.ReviewModel, "duration", time.Since(started),
				"findings", len(out.Findings))
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		e.log.Warn("review engine failed", "run_id", pr.RunID, "duration", time.Since(engineStarted), "error", err)
		return nil, err
	}

	var summaries []string
	var candidates []candidate
	reviewed := 0
	for _, out := range outputs {
		if out == nil {
			continue
		}
		reviewed++
		if s := strings.TrimSpace(out.Summary); s != "" {
			summaries = append(summaries, s)
		}
		for _, c := range out.Findings {
			if files[c.Path] != nil {
				candidates = append(candidates, c)
			}
		}
	}
	if reviewed == 0 {
		e.log.Warn("review engine received no usable batch output", "run_id", pr.RunID, "batches", len(batches),
			"duration", time.Since(engineStarted))
		return nil, errors.New("no part of the pull request could be reviewed")
	}

	verdicts, err := e.verify(ctx, pr, files, candidates, record, note)
	if err != nil {
		e.log.Warn("review verification failed", "run_id", pr.RunID, "duration", time.Since(engineStarted), "error", err)
		return nil, err
	}

	findings := postprocess(candidates, verdicts, files, settings, prior)
	e.log.Info("finding validation completed", "run_id", pr.RunID, "candidates", len(candidates),
		"findings", len(findings), "duration", time.Since(engineStarted))
	e.log.Info("review engine completed", "run_id", pr.RunID, "batches", len(batches),
		"duration", time.Since(engineStarted))
	return &Result{
		Summary:  strings.Join(summaries, "\n\n"),
		Findings: findings,
		Notes:    notes,
	}, nil
}

// verify returns a verdict for each candidate by index. A candidate without
// one is treated as rejected.
func (e *Engine) verify(ctx context.Context, pr PRInfo, files map[string]*FileInput, candidates []candidate, record Recorder, note func(string)) (map[int]verdict, error) {
	verdicts := map[int]verdict{}
	var mu sync.Mutex

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(e.cfg.Parallelism)
	chunkCount := (len(candidates) + verifyChunk - 1) / verifyChunk
	for start := 0; start < len(candidates); start += verifyChunk {
		end := min(start+verifyChunk, len(candidates))
		g.Go(func() error {
			started := time.Now()
			batchIndex := start/verifyChunk + 1
			e.log.Info("verification batch started", "run_id", pr.RunID, "batch_index", batchIndex,
				"batch_count", chunkCount, "findings", end-start, "model", e.cfg.VerifyModel)
			var out verifyOutput
			prompt := verifyPrompt(pr, files, candidates, start, end)
			ok, err := e.complete(gctx, StageVerify, e.cfg.VerifyModel, verifySystemPrompt,
				prompt, verifySchema, &out, record, pr.RunID, batchIndex, chunkCount)
			if err != nil {
				e.log.Warn("verification batch failed", "run_id", pr.RunID, "batch_index", batchIndex,
					"batch_count", chunkCount, "model", e.cfg.VerifyModel, "duration", time.Since(started), "error", err)
				return err
			}
			if !ok {
				e.log.Warn("verification batch completed without usable output", "run_id", pr.RunID,
					"batch_index", batchIndex, "batch_count", chunkCount, "model", e.cfg.VerifyModel,
					"duration", time.Since(started))
				note("Some findings could not be verified and were left out.")
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			for _, v := range out.Verdicts {
				// Ignore ids outside this chunk; the model may invent them.
				if v.ID >= start && v.ID < end {
					verdicts[v.ID] = v
				}
			}
			e.log.Info("verification batch completed", "run_id", pr.RunID, "batch_index", batchIndex,
				"batch_count", chunkCount, "model", e.cfg.VerifyModel, "duration", time.Since(started),
				"verdicts", len(out.Verdicts))
			return nil
		})
	}

	return verdicts, g.Wait()
}

// complete makes one request. It returns false, without an error, when the
// response was unusable; errors are reserved for failures worth retrying the
// whole run for.
func (e *Engine) complete(ctx context.Context, stage, model, system, user string, schema json.RawMessage,
	out any, record Recorder, runID int64, batchIndex, batchCount int) (bool, error) {
	resp, err := e.llm.Complete(ctx, llm.Request{
		Model: model, System: system, User: user, Schema: schema,
		MaxTokens: e.cfg.MaxOutputTokens, Effort: e.cfg.Effort,
		RunID: runID, Stage: stage, BatchIndex: batchIndex, BatchCount: batchCount,
	})

	var incomplete *llm.IncompleteError
	if errors.As(err, &incomplete) {
		if err := record(stage, incomplete.Response); err != nil {
			return false, err
		}
		e.log.Warn("model response was incomplete", "run_id", runID, "stage", stage,
			"batch_index", batchIndex, "batch_count", batchCount, "model", incomplete.Response.Model,
			"stop_reason", incomplete.Response.StopReason, "reason", incomplete.Reason)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := record(stage, resp); err != nil {
		return false, err
	}
	if err := json.Unmarshal(resp.JSON, out); err != nil {
		e.log.Warn("model response JSON parsing failed", "run_id", runID, "stage", stage,
			"batch_index", batchIndex, "batch_count", batchCount, "model", resp.Model, "error", err)
		return false, nil
	}
	e.log.Debug("model response parsing completed", "run_id", runID, "stage", stage,
		"batch_index", batchIndex, "batch_count", batchCount, "model", resp.Model)

	return true, nil
}

func verifyPrompt(pr PRInfo, files map[string]*FileInput, candidates []candidate, start, end int) string {
	var b strings.Builder
	renderPR(&b, pr, Settings{})

	shown := map[string]bool{}
	var paths []string
	for _, c := range candidates[start:end] {
		if !shown[c.Path] {
			shown[c.Path] = true
			paths = append(paths, c.Path)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		renderFile(&b, files[p], true)
	}

	type item struct {
		ID int `json:"id"`
		candidate
	}
	items := make([]item, 0, end-start)
	for i := start; i < end; i++ {
		items = append(items, item{ID: i, candidate: candidates[i]})
	}
	raw, _ := json.MarshalIndent(items, "", "  ")
	b.WriteString("<findings>\n")
	b.Write(raw)
	b.WriteString("\n</findings>\n\nCheck each finding.")

	return b.String()
}

func batchPaths(b Batch) string {
	paths := make([]string, len(b.Files))
	for i, f := range b.Files {
		paths[i] = f.Path
	}
	return strings.Join(paths, ", ")
}

var validCategory = map[string]bool{"bug": true, "security": true, "performance": true, "maintainability": true}

// postprocess applies verdicts, thresholds, diff positions, deduplication and
// the comment cap, and returns every candidate with its final status.
func postprocess(candidates []candidate, verdicts map[int]verdict, files map[string]*FileInput, settings Settings, prior map[string]bool) []models.Finding {
	var findings []models.Finding
	seen := map[string]bool{}

	for i, c := range candidates {
		f := models.Finding{
			Path:       c.Path,
			Side:       string(diff.Right),
			StartLine:  max(c.StartLine, 1),
			EndLine:    c.EndLine,
			Category:   c.Category,
			Severity:   c.Severity,
			Confidence: clamp(c.Confidence),
			Title:      strings.TrimSpace(c.Title),
			Body:       strings.TrimSpace(c.Body),
			Suggestion: c.Suggestion,
			Status:     models.FindingCandidate,
		}
		if c.Side == string(diff.Left) {
			f.Side = string(diff.Left)
		}
		if f.EndLine < f.StartLine {
			f.EndLine = f.StartLine
		}
		if !validCategory[f.Category] {
			f.Category = "bug"
		}
		if severityRank[f.Severity] == 0 {
			f.Severity = "low"
		}
		if f.Title == "" {
			continue
		}

		v, verified := verdicts[i]
		if verified {
			f.Confidence = clamp(v.Confidence)
		}
		patch := files[c.Path].Patch
		side := diff.Side(f.Side)

		switch {
		case !verified || v.Verdict != "keep":
			f.Status = models.FindingRejected
		case f.Confidence < settings.MinConfidence, severityRank[f.Severity] < severityRank[settings.MinSeverity]:
			f.Status = models.FindingRejected
		case !patch.Commentable(side, f.StartLine, f.EndLine):
			if patch.Commentable(side, f.StartLine, f.StartLine) {
				f.EndLine = f.StartLine
			} else {
				// GitHub would reject an inline comment here.
				f.Status = models.FindingSummaryOnly
				f.Suggestion = ""
			}
		}

		f.Fingerprint = fingerprint(f, patch)
		if f.Status != models.FindingRejected {
			if prior[f.Fingerprint] || seen[f.Fingerprint] {
				f.Status = models.FindingSuppressed
			}
			seen[f.Fingerprint] = true
		}
		findings = append(findings, f)
	}

	// The most serious findings get the inline slots.
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if severityRank[a.Severity] != severityRank[b.Severity] {
			return severityRank[a.Severity] > severityRank[b.Severity]
		}
		return a.Confidence > b.Confidence
	})
	inline := 0
	for i := range findings {
		if findings[i].Status != models.FindingCandidate {
			continue
		}
		if inline >= settings.MaxComments {
			findings[i].Status = models.FindingSummaryOnly
			continue
		}
		inline++
	}

	return findings
}

// fingerprint identifies a finding across runs: the same kind of problem on
// the same code, even if the line moved or the wording changed.
func fingerprint(f models.Finding, patch *diff.Patch) string {
	anchor, ok := patch.LineText(diff.Side(f.Side), f.StartLine)
	if !ok {
		anchor = strings.ToLower(f.Title)
	}
	anchor = strings.Join(strings.Fields(anchor), " ")

	sum := sha256.Sum256([]byte(f.Path + "\x00" + f.Category + "\x00" + anchor))
	return hex.EncodeToString(sum[:])
}

func clamp(x float64) float64 {
	if math.IsNaN(x) {
		return 0
	}
	return math.Max(0, math.Min(1, x))
}
