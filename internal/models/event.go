package models

import (
	"encoding/json"
	"time"
)

type DeliveryStatus string

const (
	DeliveryReceived  DeliveryStatus = "received"
	DeliveryProcessed DeliveryStatus = "processed"
	DeliveryIgnored   DeliveryStatus = "ignored"
	DeliveryFailed    DeliveryStatus = "failed"
)

// WebhookDelivery is one GitHub event. DeliveryID is GitHub's unique ID.
type WebhookDelivery struct {
	ID          int64 `gorm:"primaryKey"`
	DeliveryID  string
	Event       string
	Action      string
	Payload     json.RawMessage `gorm:"type:json"`
	Status      DeliveryStatus  `gorm:"default:received"`
	Error       string
	ReceivedAt  time.Time `gorm:"autoCreateTime"`
	ProcessedAt *time.Time
}

func (WebhookDelivery) TableName() string { return "webhook_deliveries" }

// OutboxMessage is a task written in the same transaction as the change that
// caused it. DispatchCount identifies which dispatch a reader observed.
type OutboxMessage struct {
	ID            string          `gorm:"primaryKey;type:uuid;default:gen_random_uuid()"`
	TaskType      string          `gorm:"column:task_type"`
	Payload       json.RawMessage `gorm:"type:jsonb"`
	AvailableAt   time.Time
	DispatchedAt  *time.Time
	DispatchCount int
	CheckedAt     *time.Time
	CompletedAt   *time.Time
	FailedAt      *time.Time
	LastError     string
	CreatedAt     time.Time
}

func (OutboxMessage) TableName() string { return "outbox" }
