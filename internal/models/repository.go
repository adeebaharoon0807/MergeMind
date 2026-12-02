package models

import (
	"encoding/json"
	"time"
)

// Repository is a GitHub repository that an installation gave us access to.
type Repository struct {
	ID             int64 `gorm:"primaryKey"`
	InstallationID int64
	// GORM would otherwise map GitHubID to "git_hub_id".
	GitHubID      int64 `gorm:"column:github_id"`
	Name          string
	FullName      string
	Private       bool
	DefaultBranch string
	Enabled       bool            `gorm:"default:true"`
	Settings      json.RawMessage `gorm:"type:jsonb;default:'{}'"`
	RemovedAt     *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (Repository) TableName() string { return "repositories" }
