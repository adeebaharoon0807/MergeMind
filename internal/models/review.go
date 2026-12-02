package models

import (
	"slices"
	"time"
)

type RunStatus string

const (
	RunQueued     RunStatus = "queued"
	RunRunning    RunStatus = "running"
	RunPublishing RunStatus = "publishing"
	RunCompleted  RunStatus = "completed"
	RunFailed     RunStatus = "failed"
	RunSkipped    RunStatus = "skipped"
	RunSuperseded RunStatus = "superseded"
)

// ActiveRunStatuses must match the one_active_run_per_pr index.
var ActiveRunStatuses = []RunStatus{RunQueued, RunRunning, RunPublishing}

var runTransitions = map[RunStatus][]RunStatus{
	RunQueued:     {RunRunning, RunSkipped, RunFailed, RunSuperseded},
	RunRunning:    {RunPublishing, RunSkipped, RunFailed, RunSuperseded},
	RunPublishing: {RunCompleted, RunFailed, RunSuperseded},
}

// CanTransitionTo reports whether a run may move from s to next.
func (s RunStatus) CanTransitionTo(next RunStatus) bool {
	return slices.Contains(runTransitions[s], next)
}

func (s RunStatus) IsActive() bool {
	return slices.Contains(ActiveRunStatuses, s)
}

type RunTrigger string

const (
	TriggerOpened         RunTrigger = "opened"
	TriggerSynchronize    RunTrigger = "synchronize"
	TriggerReopened       RunTrigger = "reopened"
	TriggerReadyForReview RunTrigger = "ready_for_review"
	TriggerComment        RunTrigger = "comment"
	TriggerAPI            RunTrigger = "api"
)

type RunMode string

const (
	ModeFull        RunMode = "full"
	ModeIncremental RunMode = "incremental"
)

// ReviewRun is one attempt to review a pull request at one commit.
type ReviewRun struct {
	ID             int64 `gorm:"primaryKey"`
	PullRequestID  int64
	HeadSHA        string `gorm:"column:head_sha"`
	Trigger        RunTrigger
	Mode           RunMode   `gorm:"default:full"`
	Status         RunStatus `gorm:"default:queued"`
	StatusReason   string
	Attempt        int
	LeaseExpiresAt *time.Time
	Model          string
	PromptVersion  string
	InputTokens    int64
	OutputTokens   int64
	CostMicroUSD   int64 `gorm:"column:cost_micro_usd"`
	// Budget held in usage_periods while the run is in progress.
	ReservedMicroUSD int64 `gorm:"column:reserved_micro_usd"`
	Summary          string
	GitHubReviewID   *int64 `gorm:"column:github_review_id"`
	CheckRunID       *int64
	StartedAt        *time.Time
	FinishedAt       *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

func (ReviewRun) TableName() string { return "review_runs" }

type FindingStatus = string

const (
	// FindingCandidate is to be published as an inline comment.
	FindingCandidate FindingStatus = "candidate"
	// FindingRejected failed verification or a threshold.
	FindingRejected FindingStatus = "rejected"
	// FindingSuppressed repeats a finding already published on the PR.
	FindingSuppressed FindingStatus = "suppressed"
	FindingPublished  FindingStatus = "published"
	// FindingSummaryOnly is listed in the review summary, not inline.
	FindingSummaryOnly FindingStatus = "summary_only"
	FindingResolved    FindingStatus = "resolved"
)

// Finding is one problem reported by a review run.
type Finding struct {
	ID              int64 `gorm:"primaryKey"`
	RunID           int64
	Path            string
	StartLine       int
	EndLine         int
	Side            string `gorm:"default:RIGHT"`
	Category        string
	Severity        string
	Confidence      float64
	Title           string
	Body            string
	Suggestion      string
	Fingerprint     string
	Status          string `gorm:"default:candidate"`
	GitHubCommentID *int64 `gorm:"column:github_comment_id"`
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (Finding) TableName() string { return "findings" }

// LLMCall records the cost of one model request. It never holds prompt text.
type LLMCall struct {
	ID               int64 `gorm:"primaryKey"`
	RunID            int64
	Stage            string
	Model            string
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostMicroUSD     int64 `gorm:"column:cost_micro_usd"`
	LatencyMS        int64 `gorm:"column:latency_ms"`
	StopReason       string
	RequestID        string
	CreatedAt        time.Time
}

func (LLMCall) TableName() string { return "llm_calls" }
