package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/hibiken/asynq"
	goredis "github.com/redis/go-redis/v9"
)

const (
	relayInterval  = 500 * time.Millisecond
	relayBatch     = 100
	relayTimeout   = 10 * time.Second
	sweepInterval  = 30 * time.Second
	sweepBatch     = 500
	lostAfter      = time.Minute
	purgeInterval  = time.Hour
	purgeAfter     = 7 * 24 * time.Hour
	sweeperTimeout = 30 * time.Second
)

// Relay moves due outbox messages into Redis.
type Relay struct {
	store *repository.Store
	redis goredis.UniversalClient
	log   *slog.Logger
}

func NewRelay(store *repository.Store, redis goredis.UniversalClient, log *slog.Logger) *Relay {
	return &Relay{store: store, redis: redis, log: log}
}

// Run relays messages until ctx is cancelled.
func (r *Relay) Run(ctx context.Context) {
	every(ctx, relayInterval, func() {
		if err := r.Drain(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("outbox relay failed", "error", err)
		}
	})
}

// Drain sends every message that is currently due.
func (r *Relay) Drain(ctx context.Context) error {
	for ctx.Err() == nil {
		sent, err := r.sendBatch(ctx)
		if err != nil {
			return err
		}
		if sent < relayBatch {
			return nil
		}
	}

	return ctx.Err()
}

func (r *Relay) sendBatch(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, relayTimeout)
	defer cancel()

	// A client remembers which queue names it registered in Redis. A new one
	// per batch registers them again if Redis was wiped.
	client := asynq.NewClientFromRedisClient(r.redis)

	return r.store.DispatchOutbox(ctx, relayBatch, func(msg models.OutboxMessage) error {
		cfg, ok := taskConfigs[TaskType(msg.TaskType)]
		if !ok {
			return &repository.PermanentError{Err: fmt.Errorf("unknown task type %q", msg.TaskType)}
		}

		_, err := client.EnqueueContext(ctx, asynq.NewTask(msg.TaskType, msg.Payload),
			asynq.TaskID(msg.ID),
			asynq.Queue(cfg.queue),
			asynq.MaxRetry(cfg.maxRetry),
			asynq.Timeout(cfg.timeout),
		)
		// A conflict means an earlier send already worked.
		if errors.Is(err, asynq.ErrTaskIDConflict) {
			return nil
		}

		return err
	})
}

// Sweeper repairs the difference between what Postgres says was sent and what
// Redis still holds.
type Sweeper struct {
	store     *repository.Store
	inspector *asynq.Inspector
	log       *slog.Logger
	lostAfter time.Duration
}

func NewSweeper(store *repository.Store, redis goredis.UniversalClient, log *slog.Logger) *Sweeper {
	return &Sweeper{
		store:     store,
		inspector: asynq.NewInspectorFromRedisClient(redis),
		log:       log,
		lostAfter: lostAfter,
	}
}

// Run sweeps until ctx is cancelled.
func (s *Sweeper) Run(ctx context.Context) {
	var lastPurge time.Time

	every(ctx, sweepInterval, func() {
		sweepCtx, cancel := context.WithTimeout(ctx, sweeperTimeout)
		defer cancel()

		if err := s.Sweep(sweepCtx); err != nil && ctx.Err() == nil {
			s.log.Error("outbox sweep failed", "error", err)
		}
		if time.Since(lastPurge) < purgeInterval {
			return
		}
		lastPurge = time.Now()
		if deleted, err := s.store.PurgeOutbox(sweepCtx, purgeAfter); err != nil && ctx.Err() == nil {
			s.log.Error("outbox purge failed", "error", err)
		} else if deleted > 0 {
			s.log.Info("purged completed outbox messages", "count", deleted)
		}
	})
}

// Sweep resends lost tasks and records tasks that Asynq gave up on.
func (s *Sweeper) Sweep(ctx context.Context) error {
	messages, err := s.store.UnfinishedOutbox(ctx, s.lostAfter, sweepBatch)
	if err != nil {
		return err
	}

	for _, msg := range messages {
		if err := ctx.Err(); err != nil {
			return err
		}

		cfg, ok := taskConfigs[TaskType(msg.TaskType)]
		if !ok {
			continue
		}

		info, err := s.inspector.GetTaskInfo(cfg.queue, msg.ID)
		switch {
		case errors.Is(err, asynq.ErrTaskNotFound), errors.Is(err, asynq.ErrQueueNotFound):
			resent, err := s.store.ResendOutbox(ctx, msg)
			if err != nil {
				return err
			}
			if resent {
				s.log.Warn("task was lost by the queue and will be sent again", "task_id", msg.ID, "type", msg.TaskType)
			}
		case err != nil:
			// Never treat an unreachable Redis as a lost task.
			return fmt.Errorf("look up task: %w", err)
		case info.State == asynq.TaskStateArchived:
			// Asynq archives a task whose workers kept crashing without
			// calling the error handler.
			if err := s.store.FailOutbox(ctx, msg.ID, info.LastErr); err != nil {
				return err
			}
			s.log.Error("task failed permanently", "task_id", msg.ID, "type", msg.TaskType, "error", info.LastErr)
		}
	}

	return nil
}

func every(ctx context.Context, interval time.Duration, fn func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		fn()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
