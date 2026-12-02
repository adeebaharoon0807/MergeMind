package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/auth"
	"github.com/adeebaharoon0807/MergeMind/internal/config"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/handlers"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/database"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/logging"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/redis"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

const startupTimeout = 10 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("API stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := cfg.RequireGitHubWebhook(); err != nil {
		return err
	}
	if err := cfg.RequireDashboard(); err != nil {
		return err
	}

	log := logging.New(os.Stdout, cfg, "api")
	slog.SetDefault(log)
	if !cfg.IsDevelopment() {
		gin.SetMode(gin.ReleaseMode)
	}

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
	dashboard, err := newDashboard(cfg, store, redisClient, log)
	if err != nil {
		return err
	}

	router, err := handlers.NewRouter(handlers.RouterConfig{
		Log:            log,
		TrustedProxies: cfg.TrustedProxies,
		Store:          store,
		WebhookSecret:  cfg.GitHubWebhookSecret,
		Dashboard:      dashboard,
		Checks: map[string]handlers.Check{
			"postgres": sqlDB.PingContext,
			"redis":    func(ctx context.Context) error { return redisClient.Ping(ctx).Err() },
		},
	})
	if err != nil {
		return err
	}

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.APIPort),
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	serverErr := make(chan error, 1)
	if cfg.GitHubWebhookSecret == "" {
		log.Warn("GITHUB_WEBHOOK_SECRET is not set; POST /webhooks/github answers 503")
	}

	go func() {
		log.Info("API listening", "addr", server.Addr)
		serverErr <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErr:
		return fmt.Errorf("server failed: %w", err)
	case <-ctx.Done():
	}
	stop() // a second signal now terminates immediately

	log.Info("shutting down", "timeout", cfg.ShutdownTimeout)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown failed: %w", err)
	}
	if err := <-serverErr; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("server failed: %w", err)
	}

	log.Info("shutdown complete")
	return nil
}

// newDashboard builds the product API, or returns nil when login is not
// configured, which only development allows.
func newDashboard(cfg *config.Config, store *repository.Store, redisClient goredis.UniversalClient, log *slog.Logger) (*handlers.Dashboard, error) {
	if !cfg.Dashboard.Enabled() {
		log.Warn("login is not configured; /auth and /api answer 503")
		return nil, nil
	}

	sessions, err := auth.NewSessions(redisClient, cfg.Dashboard.SessionKey)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{Timeout: 30 * time.Second}

	d := &handlers.Dashboard{
		Config: handlers.DashboardConfig{
			ClientID:                     cfg.Dashboard.ClientID,
			ClientSecret:                 cfg.Dashboard.ClientSecret,
			WebURL:                       cfg.Dashboard.WebURL,
			APIURL:                       cfg.GitHubAPIURL,
			PublicURL:                    cfg.Dashboard.PublicURL,
			Origin:                       cfg.Dashboard.Origin,
			SecureCookies:                !cfg.IsDevelopment(),
			DefaultMonthlyBudgetMicroUSD: cfg.LLM.MonthlyBudgetMicroUSD,
		},
		Store:    store,
		Redis:    redisClient,
		Sessions: sessions,
		States:   auth.NewStates(redisClient),
		Resolver: auth.NewResolver(store, sessions, cfg.GitHubAPIURL, httpClient),
		HTTP:     httpClient,
		Log:      log,
	}
	// The App lets the settings view show the repository's .mergemind.yml.
	if cfg.HasGitHubApp() {
		d.App = github.NewApp(cfg.GitHubAppID, cfg.GitHubPrivateKey, cfg.GitHubAPIURL, httpClient)
	}

	return d, nil
}
