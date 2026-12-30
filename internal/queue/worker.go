package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/hibiken/asynq"
	goredis "github.com/redis/go-redis/v9"
)

// cleanupTimeout is how long cancelled handlers may take to return.
const cleanupTimeout = 5 * time.Second

// Handler runs one task. It must be idempotent.
type Handler func(ctx context.Context, payload []byte) error
type TerminalFailureHandler func(ctx context.Context, payload []byte, reason string) error

type WorkerConfig struct {
	Concurrency       int
	ReviewConcurrency int
	ShutdownTimeout   time.Duration
	Handlers          map[TaskType]Handler
	TerminalFailures  map[TaskType]TerminalFailureHandler
	RetryDelayFunc    asynq.RetryDelayFunc
}

// Worker relays, sweeps and runs tasks. Reviews get their own pool, because
// they take minutes and would otherwise block webhook processing.
type Worker struct {
	store   *repository.Store
	log     *slog.Logger
	cfg     WorkerConfig
	relay   *Relay
	sweeper *Sweeper
	servers []*asynq.Server
	active  sync.WaitGroup
}

func NewWorker(store *repository.Store, redis goredis.UniversalClient, log *slog.Logger, cfg WorkerConfig) (*Worker, error) {
	for taskType := range cfg.Handlers {
		if _, ok := taskConfigs[taskType]; !ok {
			return nil, fmt.Errorf("handler for unknown task type %q", taskType)
		}
	}

	w := &Worker{
		store:   store,
		log:     log,
		cfg:     cfg,
		relay:   NewRelay(store, redis, log),
		sweeper: NewSweeper(store, redis, log),
	}

	newServer := func(concurrency int, queues map[string]int) *asynq.Server {
		retryDelayFunc := cfg.RetryDelayFunc
		if retryDelayFunc == nil {
			retryDelayFunc = func(retried int, err error, task *asynq.Task) time.Duration {
				delay := retryDelay(retried, err, task)
				log.Info("task retry scheduled", "type", task.Type(), "retried", retried, "retry_after", delay)
				return delay
			}
		}
		return asynq.NewServerFromRedisClient(redis, asynq.Config{
			Concurrency:     concurrency,
			Queues:          queues,
			IsFailure:       isFailure,
			RetryDelayFunc:  retryDelayFunc,
			ErrorHandler:    asynq.ErrorHandlerFunc(w.handleError),
			ShutdownTimeout: cfg.ShutdownTimeout,
			Logger:          asynqLogger{log},
			LogLevel:        asynq.WarnLevel,
		})
	}
	w.servers = []*asynq.Server{
		newServer(cfg.Concurrency, map[string]int{QueueCritical: 6, QueueMaintenance: 1}),
		newServer(cfg.ReviewConcurrency, map[string]int{QueueReview: 1}),
	}

	return w, nil
}

// Run works until ctx is cancelled, then lets running tasks finish. Tasks that
// outlast the shutdown timeout go back to the queue.
func (w *Worker) Run(ctx context.Context) error {
	mux := asynq.NewServeMux()
	for taskType, handler := range w.cfg.Handlers {
		mux.HandleFunc(string(taskType), w.track(handler))
	}

	loopCtx, stopLoops := context.WithCancel(ctx)
	defer stopLoops()

	for i, server := range w.servers {
		if err := server.Start(mux); err != nil {
			w.shutdown(w.servers[:i])
			return fmt.Errorf("start queue server: %w", err)
		}
	}

	var loops sync.WaitGroup
	for _, loop := range []func(context.Context){w.relay.Run, w.sweeper.Run} {
		loops.Add(1)
		go func() {
			defer loops.Done()
			loop(loopCtx)
		}()
	}

	<-ctx.Done()
	loops.Wait()
	w.shutdown(w.servers)
	w.waitForHandlers()

	return nil
}

// waitForHandlers gives handlers that outlasted the shutdown timeout, and were
// just cancelled, a moment to clean up, such as releasing a review's lease.
func (w *Worker) waitForHandlers() {
	done := make(chan struct{})
	go func() {
		w.active.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(cleanupTimeout):
		w.log.Warn("some tasks did not stop in time")
	}
}

func (w *Worker) shutdown(servers []*asynq.Server) {
	var wg sync.WaitGroup
	for _, server := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			server.Shutdown()
		}()
	}
	wg.Wait()
}

// track skips tasks that already finished and records completion in Postgres
// before Asynq forgets the task.
func (w *Worker) track(handler Handler) asynq.HandlerFunc {
	return func(ctx context.Context, task *asynq.Task) error {
		w.active.Add(1)
		defer w.active.Done()

		id, ok := asynq.GetTaskID(ctx)
		if !ok {
			return Permanent(errors.New("task has no ID"))
		}

		msg, err := w.store.Outbox(ctx, id)
		if errors.Is(err, repository.ErrNotFound) {
			return Permanent(errors.New("task has no outbox record"))
		}
		if err != nil {
			return fmt.Errorf("load outbox record: %w", err)
		}
		if msg.CompletedAt != nil {
			return nil
		}
		if time.Since(msg.AvailableAt) > maxTaskAge {
			err := fmt.Errorf("task is older than %s", maxTaskAge)
			w.log.Error("task expired", "task_id", id, "type", task.Type(), "error", err)
			return Permanent(err)
		}

		if err := handler(ctx, task.Payload()); err != nil {
			var retryAfter *RetryAfterError
			if errors.As(err, &retryAfter) && retryAfter.PreserveOutboxAge {
				saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				if deferErr := w.store.DeferOutbox(saveCtx, id, retryAfter.After); deferErr != nil {
					return errors.Join(err, fmt.Errorf("defer outbox task age: %w", deferErr))
				}
			}
			return err
		}

		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := w.store.CompleteOutbox(saveCtx, id); err != nil {
			return fmt.Errorf("record completion: %w", err)
		}

		return nil
	}
}

func (w *Worker) handleError(ctx context.Context, task *asynq.Task, err error) {
	id, _ := asynq.GetTaskID(ctx)
	retried, _ := asynq.GetRetryCount(ctx)
	maxRetry, _ := asynq.GetMaxRetry(ctx)
	log := w.log.With("task_id", id, "type", task.Type(), "retried", retried, "max_retry", maxRetry, "error", err)

	// Must match how Asynq decides to archive a task.
	exhausted := retried >= maxRetry || errors.Is(err, asynq.SkipRetry)
	if !exhausted {
		if isFailure(err) {
			log.Warn("task failed and will be retried")
		} else {
			log.Info("task delayed")
		}
		return
	}

	log.Error("task failed permanently")
	if finalize := w.cfg.TerminalFailures[TaskType(task.Type())]; finalize != nil {
		finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := finalize(finalizeCtx, task.Payload(), err.Error()); err != nil {
			log.Error("could not finalize task's associated run", "error", err)
		}
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := w.store.FailOutbox(saveCtx, id, err.Error()); err != nil {
		w.log.Error("could not record task failure; the sweeper will", "task_id", id, "error", err)
	}
}

// asynqLogger adapts slog to Asynq's logger.
type asynqLogger struct{ log *slog.Logger }

func (l asynqLogger) Debug(args ...any) { l.log.Debug(fmt.Sprint(args...)) }
func (l asynqLogger) Info(args ...any)  { l.log.Info(fmt.Sprint(args...)) }
func (l asynqLogger) Warn(args ...any)  { l.log.Warn(fmt.Sprint(args...)) }
func (l asynqLogger) Error(args ...any) { l.log.Error(fmt.Sprint(args...)) }
func (l asynqLogger) Fatal(args ...any) {
	l.log.Error(fmt.Sprint(args...))
	os.Exit(1)
}
