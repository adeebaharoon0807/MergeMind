package models

import (
	"encoding/json"
	"time"
)

// User is someone who logged in to the dashboard.
type User struct {
	ID          int64 `gorm:"primaryKey"`
	GitHubID    int64 `gorm:"column:github_id"`
	Login       string
	AvatarURL   string `gorm:"column:avatar_url"`
	CreatedAt   time.Time
	LastLoginAt time.Time
}

func (User) TableName() string { return "users" }

// Audit actions.
const (
	AuditRepositoryUpdated = "repository.updated"
	AuditReviewRequested   = "review.requested"
)

// AuditEvent records a change made through the API.
type AuditEvent struct {
	ID             int64 `gorm:"primaryKey"`
	InstallationID int64
	UserID         *int64
	Action         string
	TargetID       int64
	Details        json.RawMessage `gorm:"type:jsonb;default:'{}'"`
	CreatedAt      time.Time
}

func (AuditEvent) TableName() string { return "audit_log" }
