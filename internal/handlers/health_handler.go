package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/gin-gonic/gin"
)

const readinessTimeout = 2 * time.Second

// Check reports whether a dependency is usable.
type Check func(ctx context.Context) error

type HealthHandler struct {
	log    *slog.Logger
	checks map[string]Check
}

func NewHealthHandler(log *slog.Logger, checks map[string]Check) *HealthHandler {
	return &HealthHandler{log: log, checks: checks}
}

// Live reports that the process is running. It does not check dependencies, so
// a database outage does not cause restarts.
func (h *HealthHandler) Live(c *gin.Context) {
	respondSuccess(c, http.StatusOK, gin.H{"status": "ok"})
}

// Ready reports whether every dependency is reachable. Error details go to the
// log only, because this endpoint is public.
func (h *HealthHandler) Ready(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
	defer cancel()

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		results = make(map[string]string, len(h.checks))
		healthy = true
	)

	for name, check := range h.checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := check(ctx)

			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				healthy = false
				results[name] = "unavailable"
				h.log.Warn("readiness check failed",
					"request_id", c.GetString(middleware.RequestIDKey), "check", name, "error", err)
				return
			}
			results[name] = "ok"
		}()
	}
	wg.Wait()

	if !healthy {
		respondSuccess(c, http.StatusServiceUnavailable, gin.H{"status": "unavailable", "checks": results})
		return
	}
	respondSuccess(c, http.StatusOK, gin.H{"status": "ready", "checks": results})
}
