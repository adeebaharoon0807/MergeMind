package dto

import (
	"fmt"
	"time"
)

// FieldError is one invalid input field.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ValidationError is returned with status 422.
type ValidationError struct {
	Error  string       `json:"error"`
	Fields []FieldError `json:"fields"`
}

// Money is an amount in US dollars, exact in micro-dollars.
type Money struct {
	MicroUSD int64  `json:"micro_usd"`
	USD      string `json:"usd"`
}

func NewMoney(micro int64) Money {
	return Money{MicroUSD: micro, USD: fmt.Sprintf("%.2f", float64(micro)/1e6)}
}

type User struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

type Installation struct {
	ID              int64  `json:"id"`
	AccountLogin    string `json:"account_login"`
	AccountType     string `json:"account_type"`
	Status          string `json:"status"`
	RepositoryCount int    `json:"repository_count"`
}

type Me struct {
	User          User           `json:"user"`
	Installations []Installation `json:"installations"`
}

type Repository struct {
	ID             int64       `json:"id"`
	InstallationID int64       `json:"installation_id"`
	FullName       string      `json:"full_name"`
	Private        bool        `json:"private"`
	DefaultBranch  string      `json:"default_branch"`
	Enabled        bool        `json:"enabled"`
	Permission     string      `json:"permission"`
	LastRun        *RunSummary `json:"last_run"`
}

// RepositoryConfigFile describes the repository's .mergemind.yml.
type RepositoryConfigFile struct {
	// Status is "found", "absent", "invalid" or "unavailable".
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type EffectiveSettings struct {
	Values  any               `json:"values"`
	Sources map[string]string `json:"sources"`
	// Dashboard is what is saved in MergeMind, before the file is applied.
	Dashboard map[string]any       `json:"dashboard"`
	File      RepositoryConfigFile `json:"file"`
}

type RepositoryDetail struct {
	Repository
	Settings EffectiveSettings `json:"settings"`
}

type PullRequestRef struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Author string `json:"author"`
	State  string `json:"state"`
}

type Tokens struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
}

type RunSummary struct {
	ID           int64           `json:"id"`
	PullRequest  *PullRequestRef `json:"pull_request,omitempty"`
	HeadSHA      string          `json:"head_sha"`
	Trigger      string          `json:"trigger"`
	Mode         string          `json:"mode"`
	Status       string          `json:"status"`
	StatusReason string          `json:"status_reason"`
	Cost         Money           `json:"cost"`
	CreatedAt    time.Time       `json:"created_at"`
	FinishedAt   *time.Time      `json:"finished_at"`
}

type Finding struct {
	ID              int64   `json:"id"`
	Path            string  `json:"path"`
	StartLine       int     `json:"start_line"`
	EndLine         int     `json:"end_line"`
	Side            string  `json:"side"`
	Category        string  `json:"category"`
	Severity        string  `json:"severity"`
	Confidence      float64 `json:"confidence"`
	Title           string  `json:"title"`
	Body            string  `json:"body"`
	Suggestion      string  `json:"suggestion"`
	Status          string  `json:"status"`
	GitHubCommentID *int64  `json:"github_comment_id"`
}

type RunDetail struct {
	RunSummary
	RepositoryID   int64      `json:"repository_id"`
	Model          string     `json:"model"`
	PromptVersion  string     `json:"prompt_version"`
	Tokens         Tokens     `json:"tokens"`
	Summary        string     `json:"summary"`
	GitHubReviewID *int64     `json:"github_review_id"`
	StartedAt      *time.Time `json:"started_at"`
	Findings       []Finding  `json:"findings"`
}

// Page is one page of a list, newest first. Pass NextCursor as "before" to
// get the next page; it is null on the last page.
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

type UsagePeriod struct {
	// Period is the month, as "2026-11".
	Period   string `json:"period"`
	Limit    Money  `json:"limit"`
	Spent    Money  `json:"spent"`
	Reserved Money  `json:"reserved"`
	RunCount int    `json:"run_count"`
}

type Usage struct {
	InstallationID int64         `json:"installation_id"`
	Current        UsagePeriod   `json:"current"`
	History        []UsagePeriod `json:"history"`
}

type ReviewStarted struct {
	RunID int64 `json:"run_id"`
}
