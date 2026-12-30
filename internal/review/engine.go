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
	ReviewModel        string
	VerifyModel        string
	Effort             string
	MaxOutputTokens    int64
	Parallelism        int
	RequestTokenBudget int
	Logger             *slog.Logger
}

// Engine turns batches of diffs into verified findings. It has no database or
// GitHub access, so it is tested with a fake model.
type Engine struct {
	llm llm.Client
	cfg EngineConfig
	log *slog.Logger
}

var errRecordResponse = errors.New("failed to record model response")

// stopsRun reports errors that end the attempt instead of leaving one batch
// out. After a daily quota error every other batch would fail as well, so the
// run waits for the quota and then continues.
func stopsRun(err error) bool {
	var dailyQuota *llm.DailyQuotaError
	return errors.Is(err, errRecordResponse) || errors.As(err, &dailyQuota)
}

type indexRange struct {
	start int
	end   int
}

func NewEngine(client llm.Client, cfg EngineConfig) *Engine {
	if cfg.MaxOutputTokens == 0 {
		cfg.MaxOutputTokens = defaultMaxOutputTokens
		if cfg.RequestTokenBudget > 0 {
			// Groq counts reasoning and the final structured answer together.
			outputBudget := int64(cfg.RequestTokenBudget) * 2 / 5
			if outputBudget < cfg.MaxOutputTokens {
				cfg.MaxOutputTokens = outputBudget
			}
		}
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

// BuildBatches accounts for the complete review prompt and reserves output
// tokens before choosing a per-request diff allowance.
func (e *Engine) BuildBatches(files []*FileInput, maxTotalTokens int, pr PRInfo, settings Settings) ([]Batch, []Skipped, error) {
	if e.cfg.RequestTokenBudget <= 0 {
		batches, skipped := BuildBatches(files, maxTotalTokens)
		return batches, skipped, nil
	}

	fixedPrompt := reviewPrompt(pr, settings, Batch{})
	reserved := estimateRequestTokens(reviewSystemPrompt, fixedPrompt, reviewSchema, e.cfg.MaxOutputTokens)
	available := e.cfg.RequestTokenBudget - reserved
	if available <= 0 {
		return nil, nil, fmt.Errorf("review instructions and output allowance exceed the configured %d-token request budget", e.cfg.RequestTokenBudget)
	}

	// Leave room for the margin EstimateRequestTokens adds to the diff.
	inputLimit := available * 20 / 21
	batches, skipped := BuildBatchesWithLimit(files, maxTotalTokens, inputLimit)
	return batches, skipped, nil
}

// Recorder is told about every model response, including unusable ones, so
// their cost is saved. It may be called from several goroutines.
type Recorder func(stage string, resp *llm.Response) error

type Result struct {
	Summary  string
	Findings []models.Finding
	Partial  bool
	// Notes are problems worth telling the author, such as a part of the
	// change that could not be reviewed.
	Notes []string
}

// EstimateMicro is the most a run over these batches can cost.
func (e *Engine) EstimateMicro(batches []Batch) (int64, error) {
	return e.estimateMicro(batches, nil, Settings{})
}

// EstimateMicroForReview includes pull-request metadata and repository
// instructions in the budget estimate.
func (e *Engine) EstimateMicroForReview(batches []Batch, pr PRInfo, settings Settings) (int64, error) {
	return e.estimateMicro(batches, &pr, settings)
}

func (e *Engine) estimateMicro(batches []Batch, pr *PRInfo, settings Settings) (int64, error) {
	reviewPrice, err := llm.PriceOf(e.cfg.ReviewModel)
	if err != nil {
		return 0, err
	}
	verifyPrice, err := llm.PriceOf(e.cfg.VerifyModel)
	if err != nil {
		return 0, err
	}

	var total int64
	for _, b := range batches {
		var input int64
		if pr != nil {
			input = int64(estimateInputTokens(reviewSystemPrompt, reviewPrompt(*pr, settings, b), reviewSchema))
		} else {
			base := b.tokens() + estimateTokens(reviewSystemPrompt) + estimateTokens(string(reviewSchema))
			input = int64(base + base/20 + 128)
		}
		total += reviewPrice.EstimateMicro(input, e.cfg.MaxOutputTokens)
		// Verification shows the diffs again, without full file content.
		total += verifyPrice.EstimateMicro(input, e.cfg.MaxOutputTokens)
	}

	return total, nil
}

func estimateInputTokens(system, user string, schema json.RawMessage) int {
	return llm.EstimateRequestTokens(0, system, user, string(schema))
}

func estimateRequestTokens(system, user string, schema json.RawMessage, output int64) int {
	return estimateInputTokens(system, user, schema) + int(output)
}

// Run reviews the batches. prior holds fingerprints of findings already
// published on this pull request, which are not repeated.
func (e *Engine) Run(ctx context.Context, pr PRInfo, settings Settings, batches []Batch, prior map[string]bool, record Recorder) (*Result, error) {
	engineStarted := time.Now()
	e.log.Info("review engine started", "run_id", pr.RunID, "batches", len(batches), "model", e.cfg.ReviewModel)
	files := map[string][]*FileInput{}
	for _, b := range batches {
		for _, f := range b.Files {
			files[f.Path] = append(files[f.Path], f)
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

	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var fatalMu sync.Mutex
	var fatalErr error
	batchErrors := make([]error, len(batches))
	g := &errgroup.Group{}
	g.SetLimit(e.cfg.Parallelism)
	for i, batch := range batches {
		i, batch := i, batch
		g.Go(func() error {
			started := time.Now()
			e.log.Info("review batch started", "run_id", pr.RunID, "batch_index", i+1,
				"batch_count", len(batches), "files", len(batch.Files), "model", e.cfg.ReviewModel)
			var out reviewOutput
			ok, err := e.complete(workCtx, StageReview, e.cfg.ReviewModel, reviewSystemPrompt,
				reviewPrompt(pr, settings, batch), reviewSchema, &out, record, pr.RunID, i+1, len(batches))
			if err != nil {
				e.log.Warn("review batch failed", "run_id", pr.RunID, "batch_index", i+1,
					"batch_count", len(batches), "model", e.cfg.ReviewModel, "duration", time.Since(started), "error", err)
				if stopsRun(err) {
					fatalMu.Lock()
					if fatalErr == nil {
						fatalErr = err
						cancel()
					}
					fatalMu.Unlock()
					return nil
				}
				batchErrors[i] = err
				note(fmt.Sprintf("Review batch %d/%d for %s failed and was not reviewed: %v.",
					i+1, len(batches), batchPaths(batch), err))
				return nil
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
		return nil, err
	}
	fatalMu.Lock()
	failure := fatalErr
	fatalMu.Unlock()
	if failure != nil {
		return nil, failure
	}
	if err := ctx.Err(); err != nil {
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
			if len(files[c.Path]) > 0 {
				candidates = append(candidates, c)
			}
		}
	}
	if reviewed == 0 {
		e.log.Warn("review engine received no usable batch output", "run_id", pr.RunID, "batches", len(batches),
			"duration", time.Since(engineStarted))
		for _, err := range batchErrors {
			if err != nil {
				return nil, err
			}
		}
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
		Partial:  len(notes) > 0,
		Notes:    notes,
	}, nil
}

// verify returns a verdict for each candidate by index. A candidate without
// one is treated as rejected.
func (e *Engine) verify(ctx context.Context, pr PRInfo, files map[string][]*FileInput, candidates []candidate, record Recorder, note func(string)) (map[int]verdict, error) {
	verdicts := map[int]verdict{}
	var mu sync.Mutex

	ranges, oversized := e.verificationRanges(pr, files, candidates)
	for _, i := range oversized {
		note(fmt.Sprintf("Finding in `%s:%d` could not be verified because its request exceeds the configured token budget.",
			candidates[i].Path, candidates[i].StartLine))
	}
	if len(ranges) == 0 {
		return verdicts, nil
	}

	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var fatalMu sync.Mutex
	var fatalErr error
	g := &errgroup.Group{}
	g.SetLimit(e.cfg.Parallelism)
	chunkCount := len(ranges)
	for batchIndex, r := range ranges {
		batchIndex, r := batchIndex, r
		g.Go(func() error {
			started := time.Now()
			e.log.Info("verification batch started", "run_id", pr.RunID, "batch_index", batchIndex+1,
				"batch_count", chunkCount, "findings", r.end-r.start, "model", e.cfg.VerifyModel)
			var out verifyOutput
			prompt := verifyPrompt(pr, files, candidates, r.start, r.end)
			ok, err := e.complete(workCtx, StageVerify, e.cfg.VerifyModel, verifySystemPrompt,
				prompt, verifySchema, &out, record, pr.RunID, batchIndex+1, chunkCount)
			if err != nil {
				e.log.Warn("verification batch failed", "run_id", pr.RunID, "batch_index", batchIndex+1,
					"batch_count", chunkCount, "model", e.cfg.VerifyModel, "duration", time.Since(started), "error", err)
				if stopsRun(err) {
					fatalMu.Lock()
					if fatalErr == nil {
						fatalErr = err
						cancel()
					}
					fatalMu.Unlock()
					return nil
				}
				note(fmt.Sprintf("Verification batch %d/%d failed; its findings were left out: %v.",
					batchIndex+1, chunkCount, err))
				return nil
			}
			if !ok {
				e.log.Warn("verification batch completed without usable output", "run_id", pr.RunID,
					"batch_index", batchIndex+1, "batch_count", chunkCount, "model", e.cfg.VerifyModel,
					"duration", time.Since(started))
				note("Some findings could not be verified and were left out.")
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			for _, v := range out.Verdicts {
				// Ignore ids outside this chunk; the model may invent them.
				if v.ID >= r.start && v.ID < r.end {
					verdicts[v.ID] = v
				}
			}
			e.log.Info("verification batch completed", "run_id", pr.RunID, "batch_index", batchIndex+1,
				"batch_count", chunkCount, "model", e.cfg.VerifyModel, "duration", time.Since(started),
				"verdicts", len(out.Verdicts))
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}
	fatalMu.Lock()
	err := fatalErr
	fatalMu.Unlock()
	if err != nil {
		return nil, err
	}
	return verdicts, ctx.Err()
}

func (e *Engine) verificationRanges(pr PRInfo, files map[string][]*FileInput, candidates []candidate) ([]indexRange, []int) {
	var ranges []indexRange
	var oversized []int
	for start := 0; start < len(candidates); {
		limit := min(start+verifyChunk, len(candidates))
		end := start
		for candidateEnd := start + 1; candidateEnd <= limit; candidateEnd++ {
			prompt := verifyPrompt(pr, files, candidates, start, candidateEnd)
			if e.cfg.RequestTokenBudget > 0 &&
				estimateRequestTokens(verifySystemPrompt, prompt, verifySchema, e.cfg.MaxOutputTokens) > e.cfg.RequestTokenBudget {
				break
			}
			end = candidateEnd
		}
		if end == start {
			oversized = append(oversized, start)
			start++
			continue
		}
		ranges = append(ranges, indexRange{start: start, end: end})
		start = end
	}
	return ranges, oversized
}

// complete makes one request. It returns false without an error for provider
// refusals or incomplete generations; malformed structured output is an error.
func (e *Engine) complete(ctx context.Context, stage, model, system, user string, schema json.RawMessage,
	out any, record Recorder, runID int64, batchIndex, batchCount int) (bool, error) {
	if e.cfg.RequestTokenBudget > 0 {
		estimated := estimateRequestTokens(system, user, schema, e.cfg.MaxOutputTokens)
		if estimated > e.cfg.RequestTokenBudget {
			return false, fmt.Errorf("estimated request is %d tokens, above the configured %d-token budget",
				estimated, e.cfg.RequestTokenBudget)
		}
	}
	resp, err := e.llm.Complete(ctx, llm.Request{
		Model: model, System: system, User: user, Schema: schema,
		MaxTokens: e.cfg.MaxOutputTokens, Effort: e.cfg.Effort,
		RunID: runID, Stage: stage, BatchIndex: batchIndex, BatchCount: batchCount,
	})

	var incomplete *llm.IncompleteError
	if errors.As(err, &incomplete) {
		if record != nil {
			if err := record(stage, incomplete.Response); err != nil {
				return false, fmt.Errorf("%w: %w", errRecordResponse, err)
			}
		}
		e.log.Warn("model response was incomplete", "run_id", runID, "stage", stage,
			"batch_index", batchIndex, "batch_count", batchCount, "model", incomplete.Response.Model,
			"stop_reason", incomplete.Response.StopReason, "reason", incomplete.Reason)
		if incomplete.InvalidOutput {
			return false, fmt.Errorf("%w: %s", llm.ErrInvalidResponse, incomplete.Reason)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if record != nil {
		if err := record(stage, resp); err != nil {
			return false, fmt.Errorf("%w: %w", errRecordResponse, err)
		}
	}
	if err := decodeStructuredOutput(resp.JSON, out); err != nil {
		e.log.Warn("model response JSON parsing failed", "run_id", runID, "stage", stage,
			"batch_index", batchIndex, "batch_count", batchCount, "model", resp.Model, "error", err)
		return false, fmt.Errorf("%w: %v", llm.ErrInvalidResponse, err)
	}
	e.log.Debug("model response parsing completed", "run_id", runID, "stage", stage,
		"batch_index", batchIndex, "batch_count", batchCount, "model", resp.Model)

	return true, nil
}

func verifyPrompt(pr PRInfo, files map[string][]*FileInput, candidates []candidate, start, end int) string {
	var b strings.Builder
	renderPR(&b, pr, Settings{})

	shown := map[*FileInput]bool{}
	var selected []*FileInput
	for _, c := range candidates[start:end] {
		f := fileForCandidate(c, files)
		if f != nil && !shown[f] {
			shown[f] = true
			selected = append(selected, f)
		}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if selected[i].Path != selected[j].Path {
			return selected[i].Path < selected[j].Path
		}
		return selected[i].Patch.Hunks[0].NewStart < selected[j].Patch.Hunks[0].NewStart
	})
	for _, f := range selected {
		renderFile(&b, f, true)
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

func fileForCandidate(c candidate, files map[string][]*FileInput) *FileInput {
	chunks := files[c.Path]
	for _, f := range chunks {
		if f.Patch.Commentable(diff.Side(c.Side), c.StartLine, c.EndLine) {
			return f
		}
	}
	if len(chunks) > 0 {
		return chunks[0]
	}
	return nil
}

var validCategory = map[string]bool{"bug": true, "security": true, "performance": true, "maintainability": true}

// postprocess applies verdicts, thresholds, diff positions, deduplication and
// the comment cap, and returns every candidate with its final status.
func postprocess(candidates []candidate, verdicts map[int]verdict, files map[string][]*FileInput, settings Settings, prior map[string]bool) []models.Finding {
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
		file := fileForCandidate(c, files)
		if file == nil {
			f.Status = models.FindingRejected
			findings = append(findings, f)
			continue
		}
		patch := file.Patch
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
