package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// InsertDelivery stores a webhook delivery. It returns false if GitHub already
// sent it.
func (s *Store) InsertDelivery(ctx context.Context, d *models.WebhookDelivery) (bool, error) {
	res := s.db.WithContext(ctx).
		Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "delivery_id"}}, DoNothing: true}).
		Create(d)

	return res.RowsAffected > 0, res.Error
}

func (s *Store) Delivery(ctx context.Context, deliveryID string) (*models.WebhookDelivery, error) {
	var d models.WebhookDelivery
	if err := s.db.WithContext(ctx).Where("delivery_id = ?", deliveryID).First(&d).Error; err != nil {
		return nil, notFound(err)
	}

	return &d, nil
}

// LockDelivery loads a delivery and locks it until the transaction ends, so
// two attempts at the same task cannot process it at once. Call it on a
// transaction store.
func (s *Store) LockDelivery(ctx context.Context, deliveryID string) (*models.WebhookDelivery, error) {
	var d models.WebhookDelivery
	err := s.db.WithContext(ctx).
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("delivery_id = ?", deliveryID).
		First(&d).Error
	if err != nil {
		return nil, notFound(err)
	}

	return &d, nil
}

// MarkDelivery records the outcome of processing a delivery.
func (s *Store) MarkDelivery(ctx context.Context, id int64, status models.DeliveryStatus, errText string) error {
	changes := map[string]any{"status": status, "error": errText, "processed_at": nil}
	if status != models.DeliveryReceived {
		changes["processed_at"] = gorm.Expr("NOW()")
	}

	res := s.db.WithContext(ctx).Model(&models.WebhookDelivery{}).Where("id = ?", id).Updates(changes)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// InsertOutbox records a task to send after delay. Call it on the transaction
// store of the change that caused the task.
func (s *Store) InsertOutbox(ctx context.Context, taskType string, payload json.RawMessage, delay time.Duration) (string, error) {
	var id string
	err := s.db.WithContext(ctx).Raw(
		`INSERT INTO outbox (task_type, payload, available_at)
		 VALUES (?, CAST(? AS jsonb), NOW() + make_interval(secs => ?))
		 RETURNING id`,
		taskType, string(payload), delay.Seconds(),
	).Scan(&id).Error

	return id, err
}

func (s *Store) Outbox(ctx context.Context, id string) (*models.OutboxMessage, error) {
	var msg models.OutboxMessage
	if err := s.db.WithContext(ctx).Where("id = ?", id).First(&msg).Error; err != nil {
		return nil, notFound(err)
	}

	return &msg, nil
}

// DispatchOutbox sends up to limit due messages and returns how many were
// sent. Rows are locked while being sent, so several relays can run at once.
//
// A crash after send but before commit sends a message again, so send must
// tolerate repeats. On a send error the batch stops and the rows already sent
// are kept. Returning a *PermanentError instead fails that row and continues.
func (s *Store) DispatchOutbox(ctx context.Context, limit int, send func(models.OutboxMessage) error) (int, error) {
	var (
		sent    int
		sendErr error
	)

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var messages []models.OutboxMessage
		err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("dispatched_at IS NULL AND completed_at IS NULL AND failed_at IS NULL AND available_at <= NOW()").
			Order("available_at").
			Limit(limit).
			Find(&messages).Error
		if err != nil {
			return err
		}

		for _, msg := range messages {
			row := tx.Model(&models.OutboxMessage{}).Where("id = ?", msg.ID)

			var permanent *PermanentError
			err := send(msg)
			switch {
			case errors.As(err, &permanent):
				err = row.Updates(map[string]any{"failed_at": gorm.Expr("NOW()"), "last_error": err.Error()}).Error
			case err != nil:
				sendErr = err
				return row.Update("last_error", err.Error()).Error
			default:
				sent++
				err = row.Updates(map[string]any{
					"dispatched_at":  gorm.Expr("NOW()"),
					"dispatch_count": gorm.Expr("dispatch_count + 1"),
					"last_error":     "",
				}).Error
			}
			if err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return 0, err
	}

	return sent, sendErr
}

// PermanentError marks an outbox message that can never be sent.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// CompleteOutbox records that a task finished.
func (s *Store) CompleteOutbox(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Model(&models.OutboxMessage{}).
		Where("id = ? AND completed_at IS NULL", id).
		Updates(map[string]any{"completed_at": gorm.Expr("NOW()"), "failed_at": nil, "last_error": ""}).Error
}

// FailOutbox records that a task will not be tried again.
func (s *Store) FailOutbox(ctx context.Context, id, reason string) error {
	return s.db.WithContext(ctx).Model(&models.OutboxMessage{}).
		Where("id = ? AND completed_at IS NULL AND failed_at IS NULL", id).
		Updates(map[string]any{"failed_at": gorm.Expr("NOW()"), "last_error": reason}).Error
}

// DeferOutbox extends a task's age window to its next scheduled attempt.
func (s *Store) DeferOutbox(ctx context.Context, id string, delay time.Duration) error {
	res := s.db.WithContext(ctx).Model(&models.OutboxMessage{}).
		Where("id = ? AND completed_at IS NULL AND failed_at IS NULL", id).
		Update("available_at", gorm.Expr("NOW() + make_interval(secs => ?)", delay.Seconds()))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}

	return nil
}

// UnfinishedOutbox returns messages sent more than age ago that have neither
// finished nor failed, least recently checked first, and marks them checked.
func (s *Store) UnfinishedOutbox(ctx context.Context, age time.Duration, limit int) ([]models.OutboxMessage, error) {
	var messages []models.OutboxMessage
	err := s.db.WithContext(ctx).Raw(
		`WITH unfinished AS MATERIALIZED (
		     SELECT id FROM outbox
		     WHERE dispatched_at < NOW() - make_interval(secs => ?)
		       AND completed_at IS NULL AND failed_at IS NULL
		     ORDER BY checked_at NULLS FIRST, dispatched_at
		     LIMIT ?
		     FOR UPDATE SKIP LOCKED
		 )
		 UPDATE outbox SET checked_at = NOW()
		 FROM unfinished WHERE outbox.id = unfinished.id
		 RETURNING outbox.*`,
		age.Seconds(), limit,
	).Scan(&messages).Error

	return messages, err
}

// ResendOutbox makes a lost message due again. It does nothing if the message
// changed since it was read.
func (s *Store) ResendOutbox(ctx context.Context, msg models.OutboxMessage) (bool, error) {
	res := s.db.WithContext(ctx).Model(&models.OutboxMessage{}).
		Where("id = ? AND dispatch_count = ? AND completed_at IS NULL AND failed_at IS NULL", msg.ID, msg.DispatchCount).
		Updates(map[string]any{"dispatched_at": nil, "last_error": "task was missing from the queue"})

	return res.RowsAffected > 0, res.Error
}

// PurgeOutbox deletes messages that completed more than age ago. Failed
// messages are kept for investigation.
func (s *Store) PurgeOutbox(ctx context.Context, age time.Duration) (int64, error) {
	res := s.db.WithContext(ctx).
		Where("completed_at < NOW() - make_interval(secs => ?)", age.Seconds()).
		Delete(&models.OutboxMessage{})

	return res.RowsAffected, res.Error
}
