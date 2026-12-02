package models

import "time"

type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestClosed PullRequestState = "closed"
	PullRequestMerged PullRequestState = "merged"
)

type PullRequest struct {
	ID                int64 `gorm:"primaryKey"`
	RepositoryID      int64
	Number            int
	Title             string
	AuthorLogin       string
	AuthorAssociation string
	HeadSHA           string `gorm:"column:head_sha"`
	BaseSHA           string `gorm:"column:base_sha"`
	BaseRef           string
	IsFork            bool
	Draft             bool
	State             PullRequestState
	LastReviewedSHA   *string   `gorm:"column:last_reviewed_sha"`
	GitHubUpdatedAt   time.Time `gorm:"column:github_updated_at"`
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func (PullRequest) TableName() string { return "pull_requests" }
