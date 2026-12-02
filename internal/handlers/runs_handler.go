package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/handlers/dto"
	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/gin-gonic/gin"
)

const (
	defaultPageSize = 20
	maxPageSize     = 50
	defaultMonths   = 6
	maxMonths       = 24
)

func (d *Dashboard) listRuns(c *gin.Context) {
	id, ia, _, ok := visibleRepository(c)
	if !ok {
		return
	}

	limit := defaultPageSize
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxPageSize {
			respondError(c, http.StatusBadRequest, "limit must be a number from 1 to 50")
			return
		}
		limit = n
	}
	var before int64
	if raw := c.Query("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			respondError(c, http.StatusBadRequest, "before must be a cursor from a previous page")
			return
		}
		before = n
	}

	ctx := c.Request.Context()
	scope := ia.Scope()
	// One extra row tells whether there is another page.
	runs, err := d.Store.Runs(ctx, scope, id, before, limit+1)
	if err != nil {
		d.internalError(c, "could not list runs", err)
		return
	}
	page := dto.Page[dto.RunSummary]{Items: []dto.RunSummary{}}
	if len(runs) > limit {
		runs = runs[:limit]
		cursor := strconv.FormatInt(runs[len(runs)-1].ID, 10)
		page.NextCursor = &cursor
	}

	prIDs := make([]int64, 0, len(runs))
	for _, r := range runs {
		prIDs = append(prIDs, r.PullRequestID)
	}
	prs, err := d.Store.PullRequestsByIDs(ctx, scope, prIDs)
	if err != nil {
		d.internalError(c, "could not load pull requests", err)
		return
	}
	for _, r := range runs {
		pr := prs[r.PullRequestID]
		page.Items = append(page.Items, *runSummary(r, &pr))
	}

	respondSuccess(c, http.StatusOK, page)
}

func (d *Dashboard) getRun(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	ctx := c.Request.Context()

	// The run's tenant is not known yet, so look in each one the user sees.
	for _, ia := range middleware.Access(c).Installations {
		scope := ia.Scope()
		run, err := d.Store.Run(ctx, scope, id)
		if errors.Is(err, repository.ErrNotFound) {
			continue
		}
		if err != nil {
			d.internalError(c, "could not load run", err)
			return
		}

		pr, err := d.Store.PullRequest(ctx, scope, run.PullRequestID)
		if err != nil {
			notFoundOr(c, d, err, "could not load pull request")
			return
		}
		findings, err := d.Store.Findings(ctx, run.ID)
		if err != nil {
			d.internalError(c, "could not load findings", err)
			return
		}

		includeRejected := c.Query("include_rejected") == "true"
		out := dto.RunDetail{
			RunSummary: *runSummary(*run, pr), RepositoryID: pr.RepositoryID, Model: run.Model,
			PromptVersion: run.PromptVersion, Tokens: dto.Tokens{Input: run.InputTokens, Output: run.OutputTokens},
			Summary: run.Summary, GitHubReviewID: run.GitHubReviewID, StartedAt: run.StartedAt, Findings: []dto.Finding{},
		}
		for _, f := range findings {
			if f.Status == models.FindingRejected && !includeRejected {
				continue
			}
			out.Findings = append(out.Findings, dto.Finding{
				ID: f.ID, Path: f.Path, StartLine: f.StartLine, EndLine: f.EndLine, Side: f.Side, Category: f.Category,
				Severity: f.Severity, Confidence: f.Confidence, Title: f.Title, Body: f.Body, Suggestion: f.Suggestion,
				Status: f.Status, GitHubCommentID: f.GitHubCommentID,
			})
		}
		respondSuccess(c, http.StatusOK, out)
		return
	}

	respondError(c, http.StatusNotFound, "Not found")
}

func (d *Dashboard) getUsage(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if _, ok := middleware.Access(c).Installation(id); !ok {
		respondError(c, http.StatusNotFound, "Not found")
		return
	}

	months := defaultMonths
	if raw := c.Query("months"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxMonths {
			respondError(c, http.StatusBadRequest, "months must be a number from 1 to 24")
			return
		}
		months = n
	}

	periods, err := d.Store.UsagePeriods(c.Request.Context(), id, months)
	if err != nil {
		d.internalError(c, "could not load usage", err)
		return
	}

	now := time.Now().UTC()
	thisMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	out := dto.Usage{
		InstallationID: id,
		// A month with no reviews yet has no row; show the default limit.
		Current: dto.UsagePeriod{Period: thisMonth.Format("2006-01"), Limit: dto.NewMoney(d.Config.DefaultMonthlyBudgetMicroUSD),
			Spent: dto.NewMoney(0), Reserved: dto.NewMoney(0)},
		History: []dto.UsagePeriod{},
	}
	for _, p := range periods {
		up := dto.UsagePeriod{
			Period: p.Period.UTC().Format("2006-01"), Limit: dto.NewMoney(p.LimitMicroUSD), Spent: dto.NewMoney(p.SpentMicroUSD),
			Reserved: dto.NewMoney(p.ReservedMicroUSD), RunCount: p.RunCount,
		}
		if up.Period == out.Current.Period {
			out.Current = up
		}
		out.History = append(out.History, up)
	}

	respondSuccess(c, http.StatusOK, out)
}
