package review

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
)

// Publisher handles review:publish. It posts a finished review to GitHub and
// closes the run's check, for every way a run can end.
//
// Posting is made safe to retry by the hidden marker in each review: a retry
// first looks for a review it already posted and adopts it.
type Publisher struct {
	store *repository.Store
	app   GitHubApp
	log   *slog.Logger
	// slug is the App's URL name; its bot account is "<slug>[bot]".
	slug string
}

func NewPublisher(store *repository.Store, app GitHubApp, log *slog.Logger, slug string) *Publisher {
	return &Publisher{store: store, app: app, log: log, slug: slug}
}

func (p *Publisher) botLogin() string { return p.slug + "[bot]" }

func (p *Publisher) Handle(ctx context.Context, payload []byte) error {
	var task queue.RunReviewPayload
	if err := queue.DecodePayload(payload, &task); err != nil {
		return err
	}

	rc, err := p.store.ReviewContext(ctx, task.RunID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	log := p.log.With("run_id", rc.Run.ID, "repository", rc.Repository.FullName, "pull_request", rc.PullRequest.Number)

	switch rc.Run.Status {
	case models.RunPublishing:
		err = p.publish(ctx, rc, log)
	case models.RunCompleted, models.RunSkipped, models.RunFailed, models.RunSuperseded:
		err = p.closeCheck(ctx, rc)
	default:
		// Still queued or running; the runner queues this task again when
		// the run ends.
		return nil
	}
	if err == nil {
		return nil
	}

	if retry := asRetryAfter(err); retry != nil {
		return retry
	}
	if permanent(err) || queue.IsLastAttempt(ctx) {
		log.Error("publishing failed", "error", err)
		if rc.Run.Status == models.RunPublishing {
			return p.giveUp(context.WithoutCancel(ctx), rc, "the review could not be posted to GitHub")
		}
		return nil
	}

	log.Warn("publishing attempt failed and will be retried", "error", err)
	return err
}

func (p *Publisher) client(rc *repository.ReviewContext) (*github.Client, bool) {
	if p.app == nil || rc.Installation.Status != models.InstallationActive || rc.Repository.RemovedAt != nil {
		return nil, false
	}
	return p.app.Installation(rc.Installation.GitHubID), true
}

func (p *Publisher) publish(ctx context.Context, rc *repository.ReviewContext, log *slog.Logger) error {
	gh, ok := p.client(rc)
	if !ok {
		if p.app == nil {
			return queue.Permanent(errNoApp)
		}
		return p.giveUp(ctx, rc, "the repository is no longer accessible")
	}

	run := rc.Run
	repo := rc.Repository.FullName
	settings := ParseSettings(rc.Repository.Settings)

	findings, err := p.store.Findings(ctx, run.ID)
	if err != nil {
		return err
	}
	inline, summaryOnly := split(findings)

	// Clean incremental reviews stay quiet; the check still reports them.
	shouldPost := len(inline) > 0 || summaryOnly > 0 ||
		(run.Mode == models.ModeFull && *settings.PostSummaryWhenClean)

	if shouldPost && run.GitHubReviewID == nil {
		reviewID, err := p.findPosted(ctx, gh, rc)
		if err != nil {
			return err
		}
		if reviewID == 0 {
			if reviewID, err = p.post(ctx, gh, rc, inline); err != nil {
				return err
			}
			log.Info("review posted", "review_id", reviewID, "inline_comments", len(inline))
		} else {
			log.Info("adopted a review posted by an earlier attempt", "review_id", reviewID)
		}
		if err := p.store.SetGitHubReviewID(ctx, run.ID, reviewID); err != nil {
			return err
		}
		run.GitHubReviewID = &reviewID
	}

	if run.GitHubReviewID != nil && len(inline) > 0 {
		if err := p.recordComments(ctx, gh, rc, *run.GitHubReviewID); err != nil {
			return err
		}
	}

	if run.CheckRunID != nil {
		if findings, err = p.store.Findings(ctx, run.ID); err != nil {
			return err
		}
		if err := p.updateCheck(ctx, gh, repo, *run.CheckRunID, PublishedCheck(run, findings, settings)); err != nil {
			return err
		}
	}

	return p.store.Transaction(ctx, func(tx *repository.Store) error {
		to := models.RunCompleted
		reason := ""
		if run.StatusReason == partialReviewStatusReason {
			to = models.RunFailed
			reason = run.StatusReason
		}
		err := tx.TransitionRun(ctx, run.ID, models.RunPublishing, to, reason)
		if errors.Is(err, repository.ErrConflict) {
			// Superseded while publishing; what was posted stays posted.
			return nil
		}
		if err != nil {
			return err
		}
		if to == models.RunFailed {
			return nil
		}
		return tx.SetLastReviewedSHA(ctx, rc.PullRequest.ID, run.HeadSHA)
	})
}

// split separates findings to post inline from the number listed only in the
// summary.
func split(findings []models.Finding) (inline []models.Finding, summaryOnly int) {
	for _, f := range findings {
		switch f.Status {
		case models.FindingCandidate:
			inline = append(inline, f)
		case models.FindingSummaryOnly:
			summaryOnly++
		}
	}
	return inline, summaryOnly
}

// findPosted returns the review an earlier attempt posted for this run, or 0.
// Only reviews by MergeMind's own bot count, so nobody can plant a marker.
func (p *Publisher) findPosted(ctx context.Context, gh *github.Client, rc *repository.ReviewContext) (int64, error) {
	reviews, err := gh.ListReviews(ctx, rc.Repository.FullName, rc.PullRequest.Number)
	if err != nil {
		return 0, fmt.Errorf("list reviews: %w", err)
	}
	marker := runMarker(rc.Run.ID)
	for _, r := range reviews {
		if strings.EqualFold(r.User.Login, p.botLogin()) && strings.Contains(r.Body, marker) {
			return r.ID, nil
		}
	}

	return 0, nil
}

// post creates the review. If GitHub refuses an inline comment, for example
// because its line left the diff, it posts again with every finding in the
// summary.
func (p *Publisher) post(ctx context.Context, gh *github.Client, rc *repository.ReviewContext, inline []models.Finding) (int64, error) {
	run := rc.Run
	req := github.ReviewRequest{
		CommitID: run.HeadSHA,
		Event:    "COMMENT",
		Body:     ReviewBody(run, len(inline), p.slug),
		Comments: comments(inline),
	}

	review, err := gh.CreateReview(ctx, rc.Repository.FullName, rc.PullRequest.Number, req)
	if errors.Is(err, github.ErrUnprocessable) && len(inline) > 0 {
		p.log.Warn("GitHub refused the inline comments; posting them in the summary", "run_id", run.ID, "error", err)
		if err := p.store.MoveFindingsToSummary(ctx, run.ID); err != nil {
			return 0, err
		}
		run.Summary = withFindings(run.Summary, inline)
		req.Body, req.Comments = ReviewBody(run, 0, p.slug), nil
		review, err = gh.CreateReview(ctx, rc.Repository.FullName, rc.PullRequest.Number, req)
	}
	if err != nil {
		return 0, fmt.Errorf("create review: %w", err)
	}

	return review.ID, nil
}

func comments(findings []models.Finding) []github.ReviewComment {
	out := make([]github.ReviewComment, 0, len(findings))
	for _, f := range findings {
		c := github.ReviewComment{Path: f.Path, Body: CommentBody(f), Line: f.EndLine, Side: f.Side}
		if f.StartLine < f.EndLine {
			c.StartLine, c.StartSide = f.StartLine, f.Side
		}
		out = append(out, c)
	}
	return out
}

// withFindings adds findings that could not be posted inline to a summary.
func withFindings(summary string, findings []models.Finding) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(summary))
	b.WriteString("\n\n**Findings**\n")
	for _, f := range findings {
		fmt.Fprintf(&b, "\n- **%s** `%s:%d`: %s", f.Severity, f.Path, f.StartLine, f.Title)
	}
	return strings.TrimSpace(b.String())
}

// recordComments links each posted comment to its finding by the marker in
// its body. Candidates without a comment move to the summary.
func (p *Publisher) recordComments(ctx context.Context, gh *github.Client, rc *repository.ReviewContext, reviewID int64) error {
	posted, err := gh.ListReviewComments(ctx, rc.Repository.FullName, rc.PullRequest.Number, reviewID)
	if err != nil {
		return fmt.Errorf("list review comments: %w", err)
	}

	ids := map[int64]int64{}
	for _, c := range posted {
		if findingID, ok := parseFindingMarker(c.Body); ok {
			ids[findingID] = c.ID
		}
	}
	if err := p.store.MarkFindingsPublished(ctx, rc.Run.ID, ids); err != nil {
		return err
	}

	return p.store.MoveFindingsToSummary(ctx, rc.Run.ID)
}

// closeCheck completes the check of a run that has ended. Completing a check
// twice is harmless, so this needs no bookkeeping.
func (p *Publisher) closeCheck(ctx context.Context, rc *repository.ReviewContext) error {
	if rc.Run.CheckRunID == nil {
		return nil
	}
	gh, ok := p.client(rc)
	if !ok {
		return nil
	}

	result := FinishedCheck(rc.Run)
	if rc.Run.Status == models.RunCompleted {
		findings, err := p.store.Findings(ctx, rc.Run.ID)
		if err != nil {
			return err
		}
		result = PublishedCheck(rc.Run, findings, ParseSettings(rc.Repository.Settings))
	}

	return p.updateCheck(ctx, gh, rc.Repository.FullName, *rc.Run.CheckRunID, result)
}

func (p *Publisher) updateCheck(ctx context.Context, gh *github.Client, repo string, checkRunID int64, res CheckResult) error {
	err := gh.UpdateCheckRun(ctx, repo, checkRunID, github.CheckRun{
		Status:     "completed",
		Conclusion: res.Conclusion,
		Output:     &github.CheckOutput{Title: res.Title, Summary: res.Summary},
	})
	if err != nil {
		return fmt.Errorf("update check run: %w", err)
	}
	return nil
}

// giveUp fails a run that cannot be published and closes its check if it
// can.
func (p *Publisher) giveUp(ctx context.Context, rc *repository.ReviewContext, reason string) error {
	err := p.store.TransitionRun(ctx, rc.Run.ID, models.RunPublishing, models.RunFailed, reason)
	if err != nil && !errors.Is(err, repository.ErrConflict) {
		return err
	}

	if gh, ok := p.client(rc); ok && rc.Run.CheckRunID != nil {
		rc.Run.Status, rc.Run.StatusReason = models.RunFailed, reason
		if err := p.updateCheck(ctx, gh, rc.Repository.FullName, *rc.Run.CheckRunID, FinishedCheck(rc.Run)); err != nil {
			p.log.Warn("could not close the check of a failed run", "run_id", rc.Run.ID, "error", err)
		}
	}

	return nil
}
