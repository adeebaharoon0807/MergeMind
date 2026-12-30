package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/config"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/llm"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/database"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/logging"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/redis"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/review"
	"github.com/adeebaharoon0807/MergeMind/internal/webhook"
)

const startupTimeout = 10 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("worker stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := cfg.RequireGitHubApp(); err != nil {
		return err
	}
	if err := cfg.RequireLLM(); err != nil {
		return err
	}
	// Budgets cannot be enforced for a model without a known price.
	for _, model := range []string{cfg.LLM.Model, cfg.LLM.VerifyModel} {
		if _, err := llm.PriceOf(model); err != nil {
			return fmt.Errorf("invalid configuration: %w", err)
		}
	}

	log := logging.New(os.Stdout, cfg, "worker")
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startCtx, cancelStart := context.WithTimeout(ctx, startupTimeout)
	defer cancelStart()

	db, err := database.NewPostgres(startCtx, cfg.DatabaseURL, log)
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer func() { _ = sqlDB.Close() }()

	redisClient, err := redis.New(startCtx, cfg.RedisAddr, cfg.RedisPassword)
	if err != nil {
		return err
	}
	defer func() { _ = redisClient.Close() }()

	store := repository.New(db)

	var app *github.App
	// A nil *github.App inside the interface would not compare equal to nil.
	var reviewApp review.GitHubApp
	if cfg.HasGitHubApp() {
		app = github.NewApp(cfg.GitHubAppID, cfg.GitHubPrivateKey, cfg.GitHubAPIURL, nil)
		reviewApp = app
	} else {
		log.Warn("GitHub App credentials are not set; deliveries that need the GitHub API will fail")
	}
	var llmClient llm.Client
	apiKeyName := "GEMINI_API_KEY"
	switch cfg.LLM.Provider {
	case "gemini":
		llmClient = llm.NewGeminiWithOptions(cfg.LLM.APIKey, cfg.LLM.BaseURL, llm.GeminiOptions{
			RequestsPerMinute: cfg.LLM.GeminiRequestsPerMinute,
			RequestsPerDay:    cfg.LLM.GeminiRequestsPerDay,
			MaxRetries:        cfg.LLM.GeminiMaxRetries,
			Log:               log,
		})
	case "anthropic":
		apiKeyName = "LLM_API_KEY"
		llmClient = llm.NewAnthropic(cfg.LLM.APIKey, cfg.LLM.BaseURL)
	case "groq":
		apiKeyName = "GROQ_API_KEY"
		llmClient = llm.NewGroqWithTPMBudget(cfg.LLM.APIKey, cfg.LLM.BaseURL, cfg.LLM.GroqTPMBudget)
	default:
		return fmt.Errorf("unsupported LLM provider %q", cfg.LLM.Provider)
	}
	if cfg.LLM.APIKey == "" {
		log.Warn(apiKeyName + " is not set; reviews will fail")
	}
	processor := webhook.NewProcessor(store, app, log, cfg.GitHubAppSlug)

	engine := review.NewEngine(review.NewResumableClient(llmClient, store, log), review.EngineConfig{
		ReviewModel:        cfg.LLM.Model,
		VerifyModel:        cfg.LLM.VerifyModel,
		Effort:             cfg.LLM.Effort,
		RequestTokenBudget: cfg.LLM.GroqRequestTokenBudget,
		Logger:             log,
	})
	runner := review.NewRunner(store, reviewApp, engine, log, review.RunnerConfig{
		MonthlyBudgetMicroUSD: cfg.LLM.MonthlyBudgetMicroUSD,
		MaxDiffTokens:         cfg.LLM.MaxDiffTokens,
	})

	worker, err := queue.NewWorker(store, redisClient, log, queue.WorkerConfig{
		Concurrency:       cfg.WorkerConcurrency,
		ReviewConcurrency: cfg.ReviewConcurrency,
		ShutdownTimeout:   cfg.ShutdownTimeout,
		Handlers: map[queue.TaskType]queue.Handler{
			queue.TaskProcessWebhook:   processor.Handle,
			queue.TaskSyncInstallation: processor.SyncInstallation,
			queue.TaskRunReview:        runner.Handle,
			queue.TaskPublishReview:    review.NewPublisher(store, reviewApp, log, cfg.GitHubAppSlug).Handle,
		},
		TerminalFailures: map[queue.TaskType]queue.TerminalFailureHandler{
			queue.TaskRunReview: runner.FinalizeTaskFailure,
		},
	})
	if err != nil {
		return err
	}

	log.Info("worker started")
	if err := worker.Run(ctx); err != nil {
		return err
	}
	log.Info("worker stopped")

	return nil
}
