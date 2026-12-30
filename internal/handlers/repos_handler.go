package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/auth"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/handlers/dto"
	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/review"
	"github.com/adeebaharoon0807/MergeMind/internal/webhook"
	"github.com/gin-gonic/gin"
)

// pullRequestTimeout bounds the GitHub call made to look up a pull request.
const pullRequestTimeout = 10 * time.Second

// repoConfigTimeout bounds the GitHub call made to show the settings file.
const repoConfigTimeout = 2 * time.Second

func (d *Dashboard) listRepositories(c *gin.Context) {
	ctx := c.Request.Context()
	access := middleware.Access(c)

	var only int64
	if raw := c.Query("installation_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			respondError(c, http.StatusBadRequest, "installation_id must be a number")
			return
		}
		only = id
	}

	out := []dto.Repository{}
	for i := range access.Installations {
		ia := &access.Installations[i]
		if only != 0 && ia.InstallationID != only {
			continue
		}
		scope := ia.Scope()
		repos, err := d.Store.Repositories(ctx, scope)
		if err != nil {
			d.internalError(c, "could not list repositories", err)
			return
		}
		ids := make([]int64, len(repos))
		for j, r := range repos {
			ids[j] = r.ID
		}
		latest, err := d.Store.LatestRuns(ctx, scope, ids)
		if err != nil {
			d.internalError(c, "could not load latest runs", err)
			return
		}
		for _, r := range repos {
			var last *dto.RunSummary
			if run, ok := latest[r.ID]; ok {
				last = runSummary(run, nil)
			}
			out = append(out, repositoryDTO(r, ia.Repos[r.ID], last))
		}
	}

	respondSuccess(c, http.StatusOK, out)
}

func (d *Dashboard) getRepository(c *gin.Context) {
	id, ia, level, ok := visibleRepository(c)
	if !ok {
		return
	}
	d.showRepository(c, id, ia, level, http.StatusOK)
}

func (d *Dashboard) showRepository(c *gin.Context, id int64, ia *auth.InstallationAccess, level auth.Level, status int) {
	ctx := c.Request.Context()
	scope := ia.Scope()
	repo, err := d.Store.Repository(ctx, scope, id)
	if err != nil {
		notFoundOr(c, d, err, "could not load repository")
		return
	}
	latest, err := d.Store.LatestRuns(ctx, scope, []int64{id})
	if err != nil {
		d.internalError(c, "could not load latest run", err)
		return
	}
	var last *dto.RunSummary
	if run, ok := latest[id]; ok {
		last = runSummary(run, nil)
	}

	dashboard := review.DecodeSettings(repo.Settings)
	fileValues, file := d.repoConfig(ctx, ia, repo)
	values, sources := review.EffectiveSettings(dashboard, fileValues)

	respondSuccess(c, status, dto.RepositoryDetail{
		Repository: repositoryDTO(*repo, level, last),
		Settings:   dto.EffectiveSettings{Values: values, Sources: sources, Dashboard: dashboard, File: file},
	})
}

// repoConfig reads .mergemind.yml from the default branch, as the next
// review would see it once merged. It is best-effort.
func (d *Dashboard) repoConfig(ctx context.Context, ia *auth.InstallationAccess, repo *models.Repository) (map[string]any, dto.RepositoryConfigFile) {
	if d.App == nil || !ia.Active() {
		return nil, dto.RepositoryConfigFile{Status: "unavailable"}
	}
	ctx, cancel := context.WithTimeout(ctx, repoConfigTimeout)
	defer cancel()

	content, err := d.App.Installation(ia.GitHubID).GetFileContent(ctx, repo.FullName, review.RepoConfigPath, repo.DefaultBranch)
	switch {
	case errors.Is(err, github.ErrNotFound):
		return nil, dto.RepositoryConfigFile{Status: "absent"}
	case err != nil:
		return nil, dto.RepositoryConfigFile{Status: "unavailable"}
	}
	values, err := review.ParseRepoConfig(content)
	if err != nil {
		return nil, dto.RepositoryConfigFile{Status: "invalid", Error: err.Error()}
	}
	return values, dto.RepositoryConfigFile{Status: "found"}
}

type updateRepositoryRequest struct {
	Enabled *bool `json:"enabled"`
	// Settings is a JSON merge patch: a null value resets that setting.
	Settings map[string]any `json:"settings"`
}

func (d *Dashboard) updateRepository(c *gin.Context) {
	id, ia, level, ok := visibleRepository(c)
	if !ok {
		return
	}
	if level < auth.LevelAdmin {
		respondError(c, http.StatusForbidden, "Only repository admins and maintainers can change settings")
		return
	}
	if !ia.Active() {
		respondError(c, http.StatusConflict, "The installation is suspended")
		return
	}

	var req updateRepositoryRequest
	if !decodeJSON(c, &req) {
		return
	}

	ctx := c.Request.Context()
	scope := ia.Scope()
	repo, err := d.Store.Repository(ctx, scope, id)
	if err != nil {
		notFoundOr(c, d, err, "could not load repository")
		return
	}

	before := review.DecodeSettings(repo.Settings)
	var settingsJSON json.RawMessage
	after := before
	if req.Settings != nil {
		after = review.MergePatch(before, req.Settings)
		if errs := review.ValidateSettings(after); len(errs) > 0 {
			fields := make([]dto.FieldError, len(errs))
			for i, e := range errs {
				fields[i] = dto.FieldError{Field: e.Field, Message: e.Message}
			}
			c.JSON(http.StatusUnprocessableEntity, dto.ValidationError{Error: "Invalid settings", Fields: fields})
			return
		}
		if settingsJSON, err = json.Marshal(after); err != nil {
			d.internalError(c, "could not encode settings", err)
			return
		}
	}

	userID := middleware.Session(c).UserID
	details, _ := json.Marshal(map[string]any{
		"enabled":  map[string]any{"before": repo.Enabled, "after": valueOr(req.Enabled, repo.Enabled)},
		"settings": map[string]any{"before": before, "after": after},
	})
	err = d.Store.Transaction(ctx, func(tx *repository.Store) error {
		if err := tx.UpdateRepository(ctx, scope, id, req.Enabled, settingsJSON); err != nil {
			return err
		}
		return tx.InsertAudit(ctx, &models.AuditEvent{
			InstallationID: ia.InstallationID, UserID: &userID, Action: models.AuditRepositoryUpdated,
			TargetID: id, Details: details,
		})
	})
	if err != nil {
		notFoundOr(c, d, err, "could not update repository")
		return
	}

	d.showRepository(c, id, ia, level, http.StatusOK)
}

func valueOr(p *bool, fallback bool) bool {
	if p == nil {
		return fallback
	}
	return *p
}

// ensurePullRequest fetches and stores a pull request whose events never
// reached MergeMind, for example because it was opened before the App was
// installed. It returns ErrNotFound if GitHub does not have it either.
func (d *Dashboard) ensurePullRequest(ctx context.Context, ia *auth.InstallationAccess, repositoryID int64, number int) error {
	scope := ia.Scope()
	_, err := d.Store.PullRequestByNumber(ctx, scope, repositoryID, number)
	if !errors.Is(err, repository.ErrNotFound) || d.App == nil {
		return err
	}
	repo, err := d.Store.Repository(ctx, scope, repositoryID)
	if err != nil {
		return err
	}

	ghCtx, cancel := context.WithTimeout(ctx, pullRequestTimeout)
	defer cancel()
	gh, err := d.App.Installation(ia.GitHubID).GetPullRequest(ghCtx, repo.FullName, number)
	if errors.Is(err, github.ErrNotFound) {
		return repository.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("get pull request: %w", err)
	}

	pr, err := webhook.PullRequestModel(repositoryID, &gh.PullRequest)
	if err != nil {
		return err
	}
	_, err = d.Store.UpsertPullRequest(ctx, pr)
	return err
}

// requestReview starts a full review of a pull request, as "@mergemind
// review" does.
func (d *Dashboard) requestReview(c *gin.Context) {
	id, ia, level, ok := visibleRepository(c)
	if !ok {
		return
	}
	number, err := strconv.Atoi(c.Param("number"))
	if err != nil || number < 1 {
		respondError(c, http.StatusNotFound, "Not found")
		return
	}
	if level < auth.LevelWrite {
		respondError(c, http.StatusForbidden, "Only people who can push to the repository can request reviews")
		return
	}
	if !ia.Active() {
		respondError(c, http.StatusConflict, "The installation is suspended")
		return
	}

	ctx := c.Request.Context()
	scope := ia.Scope()
	userID := middleware.Session(c).UserID

	if err := d.ensurePullRequest(ctx, ia, id, number); err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			respondError(c, http.StatusNotFound, "Pull request not found in this repository; check the number")
			return
		}
		d.internalError(c, "could not load pull request", err)
		return
	}

	var run *models.ReviewRun
	var conflict string
	err = d.Store.Transaction(ctx, func(tx *repository.Store) error {
		repo, err := tx.Repository(ctx, scope, id)
		if err != nil {
			return err
		}
		pr, err := tx.PullRequestByNumber(ctx, scope, id, number)
		if err != nil {
			return err
		}
		switch {
		case !repo.Enabled:
			conflict = "The repository is disabled"
		case pr.State != models.PullRequestOpen:
			conflict = "The pull request is " + string(pr.State)
		case pr.Draft:
			conflict = "The pull request is a draft"
		}
		if conflict != "" {
			return nil
		}

		if run, err = review.StartReview(ctx, tx, scope, pr, models.TriggerAPI); err != nil {
			return err
		}
		details, _ := json.Marshal(map[string]any{"pull_request": number, "run_id": run.ID})
		return tx.InsertAudit(ctx, &models.AuditEvent{
			InstallationID: ia.InstallationID, UserID: &userID, Action: models.AuditReviewRequested,
			TargetID: id, Details: details,
		})
	})
	if errors.Is(err, repository.ErrNotFound) {
		respondError(c, http.StatusNotFound, "Pull request not found in this repository; check the number")
		return
	}
	if err != nil {
		d.internalError(c, "could not start review", err)
		return
	}
	if conflict != "" {
		respondError(c, http.StatusConflict, conflict)
		return
	}

	respondSuccess(c, http.StatusAccepted, dto.ReviewStarted{RunID: run.ID})
}
