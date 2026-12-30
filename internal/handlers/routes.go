package handlers

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/gin-gonic/gin"
)

type RouterConfig struct {
	Log            *slog.Logger
	Checks         map[string]Check
	TrustedProxies []string
	// Store and WebhookSecret enable POST /webhooks/github. Without them the
	// endpoint answers 503.
	Store         *repository.Store
	WebhookSecret string
	// Dashboard enables login and the product API. Without it, /auth and
	// /api answer 503.
	Dashboard *Dashboard
}

// NewRouter builds the HTTP router with all middleware and routes.
func NewRouter(cfg RouterConfig) (*gin.Engine, error) {
	router := gin.New()

	// Gin trusts every proxy by default, which lets clients spoof their IP.
	if err := router.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		return nil, fmt.Errorf("invalid TRUSTED_PROXIES: %w", err)
	}

	router.Use(
		middleware.RequestID(),
		middleware.AccessLog(cfg.Log),
		middleware.Recovery(cfg.Log, respondInternalError),
	)
	if cfg.Dashboard != nil {
		// Global, so it also answers preflight requests, which match no route.
		router.Use(middleware.CORS(cfg.Dashboard.Config.Origin))
	}

	health := NewHealthHandler(cfg.Log, cfg.Checks)
	router.GET("/healthz", health.Live)
	router.GET("/readyz", health.Ready)

	webhooks := NewWebhookHandler(cfg.Log, cfg.Store, cfg.WebhookSecret)
	router.POST("/webhooks/github", webhooks.GitHub)

	if cfg.Dashboard != nil {
		cfg.Dashboard.register(router)
	} else {
		registerUnavailable(router)
	}

	router.NoRoute(func(c *gin.Context) {
		event := diagnosticHeader(c.GetHeader("X-GitHub-Event"))
		deliveryID := diagnosticHeader(c.GetHeader("X-GitHub-Delivery"))
		if c.Request.URL.Path == "/webhooks/github" || event != "" || deliveryID != "" {
			cfg.Log.Warn("GitHub webhook request did not match a route",
				"request_id", c.GetString(middleware.RequestIDKey),
				"method", c.Request.Method,
				"path", c.Request.URL.Path,
				"event", event,
				"delivery_id", deliveryID,
			)
		}
		respondError(c, http.StatusNotFound, "Not found")
	})

	return router, nil
}

func diagnosticHeader(value string) string {
	if len(value) > maxHeaderValue {
		return value[:maxHeaderValue]
	}
	return value
}
