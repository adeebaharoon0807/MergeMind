package models

import "time"

type InstallationStatus string

const (
	InstallationActive    InstallationStatus = "active"
	InstallationSuspended InstallationStatus = "suspended"
	InstallationDeleted   InstallationStatus = "deleted"
)

// Installation is one tenant: a GitHub account that installed the app.
type Installation struct {
	ID           int64 `gorm:"primaryKey"`
	GitHubID     int64 `gorm:"column:github_id"`
	AccountID    int64
	AccountLogin string
	AccountType  string
	Status       InstallationStatus `gorm:"default:active"`
	SuspendedAt  *time.Time
	DeletedAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (Installation) TableName() string { return "installations" }

// UsagePeriod tracks one tenant's spend in one calendar month.
type UsagePeriod struct {
	ID               int64 `gorm:"primaryKey"`
	InstallationID   int64
	Period           time.Time `gorm:"type:date"`
	LimitMicroUSD    int64     `gorm:"column:limit_micro_usd"`
	ReservedMicroUSD int64     `gorm:"column:reserved_micro_usd"`
	SpentMicroUSD    int64     `gorm:"column:spent_micro_usd"`
	RunCount         int
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

func (UsagePeriod) TableName() string { return "usage_periods" }
