//go:build integration

package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
	"github.com/hibiken/asynq"
	goredis "github.com/redis/go-redis/v9"
)

type env struct {
	store       *repository.Store
	redis       *goredis.Client
	redisOpts   *goredis.Options
	databaseURL string
}

func newEnv(t *testing.T) env {
	t.Helper()
	databaseURL := testutil.DatabaseURL(t)
	opts := testutil.RedisOptions(t)
	return env{
		store:       repository.New(testutil.OpenDB(t, databaseURL)),
		redis:       testutil.OpenRedis(t, opts),
		redisOpts:   opts,
		databaseURL: databaseURL,
	}
}

func (e env) enqueue(t *testing.T, taskType TaskType, delay time.Duration) string {
	t.Helper()
	id, err := Enqueue(t.Context(), e.store, taskType, map[string]int{"id": 1}, delay)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e env) relay() *Relay { return NewRelay(e.store, e.redis, testutil.Logger()) }

func (e env) sweeper() *Sweeper {
	s := NewSweeper(e.store, e.redis, testutil.Logger())
	s.lostAfter = 0
	return s
}

func (e env) message(t *testing.T, id string) *models.OutboxMessage {
	t.Helper()
	msg, err := e.store.Outbox(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

// start runs a worker and returns a function that stops it and waits.
func (e env) start(t *testing.T, handlers map[TaskType]Handler) func() {
	t.Helper()
	w, err := NewWorker(e.store, e.redis, testutil.Logger(), WorkerConfig{
		Concurrency: 5, ReviewConcurrency: 2, ShutdownTimeout: 10 * time.Second, Handlers: handlers,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()

	var stopped atomic.Bool
	stop := func() {
		if stopped.Swap(true) {
			return
		}
		cancel()
		if err := <-done; err != nil {
			t.Errorf("worker: %v", err)
		}
	}
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for: %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (e env) waitCompleted(t *testing.T, id string, timeout time.Duration) {
	t.Helper()
	eventually(t, timeout, "task completion", func() bool { return e.message(t, id).CompletedAt != nil })
}

func count(n *atomic.Int32) Handler {
	return func(context.Context, []byte) error { n.Add(1); return nil }
}

func TestTaskRunsAndCompletes(t *testing.T) {
	e := newEnv(t)
	payload := make(chan string, 1)
	e.start(t, map[TaskType]Handler{TaskProcessWebhook: func(_ context.Context, p []byte) error {
		payload <- string(p)
		return nil
	}})

	id := e.enqueue(t, TaskProcessWebhook, 0)
	e.waitCompleted(t, id, 10*time.Second)
	if got := <-payload; got != `{"id": 1}` {
		t.Errorf("payload %s", got)
	}
}

func TestEveryTaskTypeIsServed(t *testing.T) {
	e := newEnv(t)
	var runs atomic.Int32
	handlers := map[TaskType]Handler{}
	for taskType := range taskConfigs {
		handlers[taskType] = count(&runs)
	}
	e.start(t, handlers)
	for taskType := range taskConfigs {
		e.waitCompleted(t, e.enqueue(t, taskType, 0), 10*time.Second)
	}
	if int(runs.Load()) != len(taskConfigs) {
		t.Errorf("ran %d of %d", runs.Load(), len(taskConfigs))
	}
}

func TestDelayedTaskWaits(t *testing.T) {
	e := newEnv(t)
	var runs atomic.Int32
	e.start(t, map[TaskType]Handler{TaskRunReview: count(&runs)})

	id := e.enqueue(t, TaskRunReview, 3*time.Second)
	time.Sleep(1500 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatal("task ran before its delay")
	}
	e.waitCompleted(t, id, 10*time.Second)
}

func TestRateLimitDoesNotUseRetries(t *testing.T) {
	e := newEnv(t)
	var attempts atomic.Int32
	var lastRetried atomic.Int32
	e.start(t, map[TaskType]Handler{TaskProcessWebhook: func(ctx context.Context, _ []byte) error {
		retried, _ := asynq.GetRetryCount(ctx)
		lastRetried.Store(int32(retried))
		if attempts.Add(1) < 3 {
			return &RetryAfterError{After: 10 * time.Millisecond, Err: errors.New("rate limited")}
		}
		return nil
	}})

	e.waitCompleted(t, e.enqueue(t, TaskProcessWebhook, 0), 30*time.Second)
	if attempts.Load() != 3 || lastRetried.Load() != 0 {
		t.Errorf("attempts=%d retried=%d, want 3 and 0", attempts.Load(), lastRetried.Load())
	}
}

func TestDailyQuotaDeferralExtendsTaskAge(t *testing.T) {
	e := newEnv(t)
	id := e.enqueue(t, TaskRunReview, 0)
	before := e.message(t, id).AvailableAt
	e.start(t, map[TaskType]Handler{TaskRunReview: func(context.Context, []byte) error {
		return &RetryAfterError{
			After:             time.Hour,
			PreserveOutboxAge: true,
			Err:               errors.New("Gemini daily request quota exhausted"),
		}
	}})

	eventually(t, 10*time.Second, "outbox age deferral", func() bool {
		return e.message(t, id).AvailableAt.After(before.Add(50 * time.Minute))
	})
}

func TestExpiredReviewTaskFinalizesAssociatedRun(t *testing.T) {
	e := newEnv(t)
	id, err := Enqueue(t.Context(), e.store, TaskRunReview, RunReviewPayload{RunID: 55}, 0)
	if err != nil {
		t.Fatal(err)
	}
	db := testutil.OpenDB(t, e.databaseURL)
	if err := db.Model(&models.OutboxMessage{}).Where("id = ?", id).
		Update("available_at", time.Now().Add(-25*time.Hour)).Error; err != nil {
		t.Fatal(err)
	}

	finalized := make(chan string, 1)
	var handlerCalls atomic.Int32
	w, err := NewWorker(e.store, e.redis, testutil.Logger(), WorkerConfig{
		Concurrency: 5, ReviewConcurrency: 2, ShutdownTimeout: 10 * time.Second,
		Handlers: map[TaskType]Handler{
			TaskRunReview: func(context.Context, []byte) error {
				handlerCalls.Add(1)
				return nil
			},
		},
		TerminalFailures: map[TaskType]TerminalFailureHandler{
			TaskRunReview: func(_ context.Context, payload []byte, reason string) error {
				finalized <- string(payload) + ":" + reason
				return nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("worker: %v", err)
		}
	})

	select {
	case got := <-finalized:
		if !strings.Contains(got, "55") || !strings.Contains(got, "older than") {
			t.Errorf("unexpected finalizer call %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("expired review task did not invoke its terminal failure handler")
	}
	if handlerCalls.Load() != 0 {
		t.Errorf("expired task reached its handler %d times", handlerCalls.Load())
	}
}

func TestFailureIsRetried(t *testing.T) {
	e := newEnv(t)
	var attempts atomic.Int32
	e.start(t, map[TaskType]Handler{TaskProcessWebhook: func(context.Context, []byte) error {
		if attempts.Add(1) == 1 {
			panic("boom")
		}
		return nil
	}})
	e.waitCompleted(t, e.enqueue(t, TaskProcessWebhook, 0), 90*time.Second)
	if attempts.Load() != 2 {
		t.Errorf("attempts=%d, want 2", attempts.Load())
	}
}

func TestTransientReviewFailuresConsumeConfiguredRetryBudget(t *testing.T) {
	e := newEnv(t)
	var attempts atomic.Int32
	var lastRetry atomic.Int32
	var delays atomic.Int32
	finalized := make(chan struct{}, 1)
	w, err := NewWorker(e.store, e.redis, testutil.Logger(), WorkerConfig{
		Concurrency: 5, ReviewConcurrency: 2, ShutdownTimeout: 10 * time.Second,
		RetryDelayFunc: func(int, error, *asynq.Task) time.Duration {
			delays.Add(1)
			return time.Millisecond
		},
		Handlers: map[TaskType]Handler{
			TaskRunReview: func(ctx context.Context, _ []byte) error {
				retry, _ := asynq.GetRetryCount(ctx)
				lastRetry.Store(int32(retry))
				attempts.Add(1)
				return &llm.TransientError{StatusCode: 503, Err: errors.New("provider unavailable")}
			},
		},
		TerminalFailures: map[TaskType]TerminalFailureHandler{
			TaskRunReview: func(context.Context, []byte, string) error {
				finalized <- struct{}{}
				return nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("worker: %v", err)
		}
	})

	id, err := Enqueue(t.Context(), e.store, TaskRunReview, RunReviewPayload{RunID: 55}, 0)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-finalized:
	case <-time.After(60 * time.Second):
		t.Fatalf("review task did not reach terminal failure: attempts=%d last_retry=%d retries_scheduled=%d", attempts.Load(), lastRetry.Load(), delays.Load())
	}
	eventually(t, 10*time.Second, "failed outbox task", func() bool {
		return e.message(t, id).FailedAt != nil
	})
	if want := taskConfigs[TaskRunReview].maxRetry + 1; int(attempts.Load()) != want {
		t.Errorf("handler attempts=%d, want initial attempt plus %d retries", attempts.Load(), taskConfigs[TaskRunReview].maxRetry)
	}
	if got := lastRetry.Load(); got != int32(taskConfigs[TaskRunReview].maxRetry) {
		t.Errorf("last Asynq retry count=%d, want %d", got, taskConfigs[TaskRunReview].maxRetry)
	}
}

func TestPermanentErrorIsRecorded(t *testing.T) {
	e := newEnv(t)
	var attempts atomic.Int32
	e.start(t, map[TaskType]Handler{TaskProcessWebhook: func(context.Context, []byte) error {
		attempts.Add(1)
		return Permanent(errors.New("bad input"))
	}})

	id := e.enqueue(t, TaskProcessWebhook, 0)
	eventually(t, 10*time.Second, "failure record", func() bool { return e.message(t, id).FailedAt != nil })
	if attempts.Load() != 1 {
		t.Errorf("attempts=%d, want 1", attempts.Load())
	}

	// The sweeper leaves failed tasks alone.
	if err := e.sweeper().Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.message(t, id).DispatchedAt == nil {
		t.Error("a failed task must not be sent again")
	}
}

func TestRedisWipeLosesNothing(t *testing.T) {
	e := newEnv(t)
	const n = 50
	var ids []string
	for range n {
		ids = append(ids, e.enqueue(t, TaskProcessWebhook, 0))
	}
	if err := e.relay().Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := e.redis.FlushDB(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}

	if err := e.sweeper().Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	e.start(t, map[TaskType]Handler{TaskProcessWebhook: count(&runs)})
	for _, id := range ids {
		e.waitCompleted(t, id, 20*time.Second)
	}
	if runs.Load() != n {
		t.Errorf("ran %d, want %d", runs.Load(), n)
	}
}

func TestSweepDoesNotResendQueuedTasks(t *testing.T) {
	e := newEnv(t)
	id := e.enqueue(t, TaskProcessWebhook, 0)
	if err := e.relay().Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := e.sweeper().Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if msg := e.message(t, id); msg.DispatchedAt == nil || msg.DispatchCount != 1 {
		t.Errorf("a waiting task was resent: %+v", msg)
	}
}

// After a wipe the queue name must be registered again, or lookups report
// existing tasks as missing.
func TestQueueIsRegisteredAgainAfterWipe(t *testing.T) {
	e := newEnv(t)
	relay := e.relay()
	e.enqueue(t, TaskProcessWebhook, 0)
	if err := relay.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := e.redis.FlushDB(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}
	id := e.enqueue(t, TaskProcessWebhook, 0)
	if err := relay.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := asynq.NewInspectorFromRedisClient(e.redis).GetTaskInfo(QueueCritical, id); err != nil {
		t.Errorf("task is not visible: %v", err)
	}
}

func TestSweepRecordsArchivedTask(t *testing.T) {
	e := newEnv(t)
	id := e.enqueue(t, TaskProcessWebhook, 0)
	if err := e.relay().Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := asynq.NewInspectorFromRedisClient(e.redis).ArchiveTask(QueueCritical, id); err != nil {
		t.Fatal(err)
	}
	if err := e.sweeper().Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.message(t, id).FailedAt == nil {
		t.Error("an archived task must be recorded as failed")
	}
}

func TestUnreachableRedis(t *testing.T) {
	e := newEnv(t)
	id := e.enqueue(t, TaskProcessWebhook, 0)
	if err := e.relay().Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	waiting := e.enqueue(t, TaskProcessWebhook, 0)

	down := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	defer func() { _ = down.Close() }()

	sweeper := NewSweeper(e.store, down, testutil.Logger())
	sweeper.lostAfter = 0
	if err := sweeper.Sweep(t.Context()); err == nil {
		t.Error("sweep must report the outage")
	}
	if e.message(t, id).DispatchedAt == nil {
		t.Error("an outage must not be mistaken for a lost task")
	}
	if err := NewRelay(e.store, down, testutil.Logger()).Drain(t.Context()); err == nil {
		t.Error("relay must report the outage")
	}
	if e.message(t, waiting).DispatchedAt != nil {
		t.Error("an unsent message must stay pending")
	}
	if err := e.relay().Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.message(t, waiting).DispatchedAt == nil {
		t.Error("the message must be sent after recovery")
	}
}

// A relay that crashes after sending but before saving sends again. Whether
// the task is still queued or already finished, it must run only once.
func TestRepeatedSendRunsOnce(t *testing.T) {
	for _, finishedFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("finishedFirst=%t", finishedFirst), func(t *testing.T) {
			e := newEnv(t)
			var runs atomic.Int32
			handlers := map[TaskType]Handler{TaskProcessWebhook: count(&runs)}
			id := e.enqueue(t, TaskProcessWebhook, 0)

			client := asynq.NewClientFromRedisClient(e.redis)
			_, err := client.Enqueue(asynq.NewTask(string(TaskProcessWebhook), []byte(`{"id": 1}`)),
				asynq.TaskID(id), asynq.Queue(QueueCritical))
			if err != nil {
				t.Fatal(err)
			}

			if !finishedFirst {
				if err := e.relay().Drain(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			e.start(t, handlers)
			e.waitCompleted(t, id, 10*time.Second)
			if finishedFirst {
				_, err := client.Enqueue(asynq.NewTask(string(TaskProcessWebhook), nil), asynq.TaskID(id), asynq.Queue(QueueCritical))
				if err != nil && !errors.Is(err, asynq.ErrTaskIDConflict) {
					t.Fatal(err)
				}
			}
			time.Sleep(2 * time.Second)
			if runs.Load() != 1 {
				t.Errorf("ran %d times, want 1", runs.Load())
			}
		})
	}
}

func TestUnknownStoredTypeFails(t *testing.T) {
	e := newEnv(t)
	id, err := e.store.InsertOutbox(t.Context(), "no:such", []byte(`{}`), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.relay().Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.message(t, id).FailedAt == nil {
		t.Error("an unknown type must be recorded as failed")
	}
	if _, err := Enqueue(t.Context(), e.store, "no:such", nil, 0); err == nil {
		t.Error("Enqueue must reject an unknown type")
	}
}

func TestShutdownLetsTaskFinish(t *testing.T) {
	e := newEnv(t)
	started := make(chan struct{})
	stop := e.start(t, map[TaskType]Handler{TaskProcessWebhook: func(context.Context, []byte) error {
		close(started)
		time.Sleep(2 * time.Second)
		return nil
	}})
	id := e.enqueue(t, TaskProcessWebhook, 0)
	<-started
	stop()
	if e.message(t, id).CompletedAt == nil {
		t.Error("shutdown must wait for the running task")
	}
}

func TestBusyReviewsDoNotBlockWebhooks(t *testing.T) {
	e := newEnv(t)
	release := make(chan struct{})
	var runs atomic.Int32
	e.start(t, map[TaskType]Handler{
		TaskRunReview:      func(context.Context, []byte) error { <-release; return nil },
		TaskProcessWebhook: count(&runs),
	})
	defer close(release)
	for range 20 {
		e.enqueue(t, TaskRunReview, 0)
	}
	time.Sleep(2 * time.Second)
	e.waitCompleted(t, e.enqueue(t, TaskProcessWebhook, 0), 10*time.Second)
}

// TestHelperWorker is not a test: TestKilledWorker runs it as its own process.
func TestHelperWorker(t *testing.T) {
	marker := os.Getenv("HELPER_MARKER")
	if marker == "" {
		t.Skip("helper process only")
	}
	db, _ := strconv.Atoi(os.Getenv("HELPER_REDIS_DB"))
	redis := testutil.OpenRedis(t, &goredis.Options{Addr: os.Getenv("HELPER_REDIS_ADDR"), DB: db})
	w, err := NewWorker(repository.New(testutil.OpenDB(t, os.Getenv("HELPER_DATABASE_URL"))), redis, testutil.Logger(), WorkerConfig{
		Concurrency: 5, ReviewConcurrency: 2, ShutdownTimeout: time.Second,
		Handlers: map[TaskType]Handler{TaskProcessWebhook: func(context.Context, []byte) error {
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				return err
			}
			select {} // hold the task until killed
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Run(context.Background())
}

func TestKilledWorkerLosesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("takes about two minutes")
	}
	e := newEnv(t)
	marker := t.TempDir() + "/started"
	id := e.enqueue(t, TaskProcessWebhook, 0)

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperWorker$")
	cmd.Env = append(os.Environ(),
		"HELPER_MARKER="+marker,
		"HELPER_DATABASE_URL="+e.databaseURL,
		"HELPER_REDIS_ADDR="+e.redisOpts.Addr,
		"HELPER_REDIS_DB="+strconv.Itoa(e.redisOpts.DB),
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	defer func() {
		if !killed {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	eventually(t, 20*time.Second, "task to start in the other process", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	if err := cmd.Process.Kill(); err != nil { // SIGKILL
		t.Fatal(err)
	}
	_ = cmd.Wait()
	killed = true

	if e.message(t, id).CompletedAt != nil {
		t.Fatal("the killed task cannot be complete")
	}
	var runs atomic.Int32
	e.start(t, map[TaskType]Handler{TaskProcessWebhook: count(&runs)})
	e.waitCompleted(t, id, 4*time.Minute)
	if runs.Load() != 1 {
		t.Errorf("ran %d times, want 1", runs.Load())
	}
}
