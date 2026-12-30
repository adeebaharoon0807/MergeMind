package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/auth"
	"github.com/adeebaharoon0807/MergeMind/internal/handlers/dto"
	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/review"
	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

// DashboardConfig holds the settings for login and the product API.
type DashboardConfig struct {
	ClientID     string
	ClientSecret string
	// WebURL is GitHub's web address; APIURL its REST API.
	WebURL string
	APIURL string
	// PublicURL is this API's external address.
	PublicURL string
	// Origin is the dashboard's origin.
	Origin string
	// SecureCookies is false only in local development over plain HTTP.
	SecureCookies bool
	// DefaultMonthlyBudgetMicroUSD is shown for a month with no spending yet.
	DefaultMonthlyBudgetMicroUSD int64
}

// Dashboard is everything the product API needs. A nil Dashboard in the
// router config makes /auth and /api answer 503.
type Dashboard struct {
	Config   DashboardConfig
	Store    *repository.Store
	Redis    goredis.UniversalClient
	Sessions *auth.Sessions
	States   *auth.States
	Resolver *auth.Resolver
	// App reads .mergemind.yml for the settings view and looks up pull requests
	// MergeMind has not seen. Without it the file's status is "unavailable" and
	// only known pull requests can be reviewed.
	App  review.GitHubApp
	HTTP *http.Client
	Log  *slog.Logger
}

// Request limits.
var (
	authLimit   = middleware.Limit{Name: "auth", Requests: 20, Window: time.Minute, Key: middleware.ByIP}
	apiLimit    = middleware.Limit{Name: "api", Requests: 300, Window: time.Minute, Key: middleware.ByUser}
	reviewLimit = middleware.Limit{Name: "review", Requests: 20, Window: time.Hour, Key: middleware.ByUser}
)

// maxJSONBody caps request bodies of the product API.
const maxJSONBody = 64 << 10

func (d *Dashboard) register(router *gin.Engine) {
	authGroup := router.Group("/auth", middleware.RateLimit(d.Redis, authLimit, d.Log))
	authGroup.GET("/github/login", d.login)
	authGroup.GET("/github/callback", d.callback)
	authGroup.POST("/logout", middleware.RequireOrigin(d.Config.Origin), d.logout)

	api := router.Group("/api/v1",
		middleware.RequireOrigin(d.Config.Origin),
		middleware.RequireSession(d.Sessions, d.Resolver, d.Log),
		middleware.RateLimit(d.Redis, apiLimit, d.Log),
	)
	api.GET("/me", d.me)
	api.GET("/repos", d.listRepositories)
	api.GET("/repos/:id", d.getRepository)
	api.PATCH("/repos/:id", d.updateRepository)
	api.GET("/repos/:id/runs", d.listRuns)
	api.POST("/repos/:id/pulls/:number/reviews", middleware.RateLimit(d.Redis, reviewLimit, d.Log), d.requestReview)
	api.GET("/runs/:id", d.getRun)
	api.GET("/installations/:id/usage", d.getUsage)
}

// registerUnavailable answers 503 when login is not configured.
func registerUnavailable(router *gin.Engine) {
	unavailable := func(c *gin.Context) {
		respondError(c, http.StatusServiceUnavailable, "Login is not configured")
	}
	router.Any("/auth/*path", unavailable)
	router.Any("/api/v1/*path", unavailable)
}

func (d *Dashboard) internalError(c *gin.Context, msg string, err error) {
	d.Log.Error(msg, "request_id", c.GetString(middleware.RequestIDKey), "error", err)
	respondInternalError(c)
}

func pathID(c *gin.Context, name string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(name), 10, 64)
	if err != nil || id < 1 {
		respondError(c, http.StatusNotFound, "Not found")
		return 0, false
	}
	return id, true
}

// visibleRepository returns the user's installation and level for a
// repository, or answers 404 if they cannot see it.
func visibleRepository(c *gin.Context) (int64, *auth.InstallationAccess, auth.Level, bool) {
	id, ok := pathID(c, "id")
	if !ok {
		return 0, nil, auth.LevelNone, false
	}
	ia, level, ok := middleware.Access(c).Repository(id)
	if !ok {
		respondError(c, http.StatusNotFound, "Not found")
		return 0, nil, auth.LevelNone, false
	}
	return id, ia, level, true
}

// decodeJSON reads a small JSON body, rejecting unknown fields.
func decodeJSON(c *gin.Context, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxJSONBody))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		respondError(c, http.StatusBadRequest, "Request body is not valid JSON for this endpoint")
		return false
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		respondError(c, http.StatusBadRequest, "Request body must hold one JSON object")
		return false
	}
	return true
}

func notFoundOr(c *gin.Context, d *Dashboard, err error, msg string) {
	if errors.Is(err, repository.ErrNotFound) {
		respondError(c, http.StatusNotFound, "Not found")
		return
	}
	d.internalError(c, msg, err)
}

func runSummary(run models.ReviewRun, pr *models.PullRequest) *dto.RunSummary {
	s := &dto.RunSummary{
		ID: run.ID, HeadSHA: run.HeadSHA, Trigger: string(run.Trigger), Mode: string(run.Mode),
		Status: string(run.Status), StatusReason: run.StatusReason, Cost: dto.NewMoney(run.CostMicroUSD),
		CreatedAt: run.CreatedAt, FinishedAt: run.FinishedAt,
	}
	if pr != nil {
		s.PullRequest = &dto.PullRequestRef{Number: pr.Number, Title: pr.Title, Author: pr.AuthorLogin, State: string(pr.State)}
	}
	return s
}

func repositoryDTO(repo models.Repository, level auth.Level, last *dto.RunSummary) dto.Repository {
	return dto.Repository{
		ID: repo.ID, InstallationID: repo.InstallationID, FullName: repo.FullName, Private: repo.Private,
		DefaultBranch: repo.DefaultBranch, Enabled: repo.Enabled, Permission: level.String(), LastRun: last,
	}
}
