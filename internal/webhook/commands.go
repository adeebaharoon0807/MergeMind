package webhook

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/review"
)

// Commands people can write in pull request comments:
//
//	@mergemind review   (a conversation comment) reviews the whole pull request again
//	@mergemind ignore   (a reply to a MergeMind comment) stops that finding coming back
//
// Only people who can write to the repository may use them, since a review
// costs money and ignoring hides a finding from everyone.
const (
	cmdReview = "review"
	cmdIgnore = "ignore"
)

// command is a parsed command and what it refers to.
type command struct {
	name                 string
	installationGitHubID int64
	repo                 github.Repository
	number               int
	sender               string
	// commentID is the comment holding the command, which gets a reaction.
	commentID int64
	kind      github.CommentKind
	// replyTo is the MergeMind comment an ignore command answers.
	replyTo int64
}

func (p *Processor) commandPattern() *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|\s)@` + regexp.QuoteMeta(p.slug) + `\s+(review|ignore)\b`)
}

func (p *Processor) parseCommandText(body string) string {
	m := p.commandPattern().FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return strings.ToLower(m[1])
}

// parseCommand reads a comment event. It returns nil and the reason when the
// event holds no command MergeMind acts on.
func (p *Processor) parseCommand(d *models.WebhookDelivery) (*command, string, error) {
	switch d.Event {
	case "issue_comment":
		var e github.IssueCommentEvent
		if err := decode(d.Payload, &e); err != nil {
			return nil, "", err
		}
		switch {
		case e.Action != "created":
			return nil, "action not handled", nil
		case e.Issue.PullRequest == nil:
			return nil, "comment is not on a pull request", nil
		case isBot(e.Sender):
			return nil, "comment is from a bot", nil
		case p.parseCommandText(e.Comment.Body) != cmdReview:
			return nil, "no command", nil
		}
		return &command{
			name: cmdReview, installationGitHubID: e.Installation.ID, repo: e.Repository,
			number: e.Issue.Number, sender: e.Sender.Login, commentID: e.Comment.ID, kind: github.OnIssueComment,
		}, "", nil

	case "pull_request_review_comment":
		var e github.PullRequestReviewCommentEvent
		if err := decode(d.Payload, &e); err != nil {
			return nil, "", err
		}
		switch {
		case e.Action != "created":
			return nil, "action not handled", nil
		case isBot(e.Sender):
			return nil, "comment is from a bot", nil
		case e.Comment.InReplyToID == 0:
			return nil, "comment is not a reply", nil
		case p.parseCommandText(e.Comment.Body) != cmdIgnore:
			return nil, "no command", nil
		}
		return &command{
			name: cmdIgnore, installationGitHubID: e.Installation.ID, repo: e.Repository,
			number: e.PullRequest.Number, sender: e.Sender.Login, commentID: e.Comment.ID,
			kind: github.OnReviewComment, replyTo: e.Comment.InReplyToID,
		}, "", nil
	}

	return nil, "event not handled", nil
}

func isBot(u github.User) bool {
	return u.Type == "Bot" || strings.HasSuffix(u.Login, "[bot]")
}

// target is the stored pull request a command refers to.
type target struct {
	installation *models.Installation
	repository   *models.Repository
	pullRequest  *models.PullRequest
}

func (t *target) scope() repository.Scope {
	return repository.InstallationScope(t.installation.ID)
}

// resolve finds the stored pull request a command refers to. It returns
// ErrNotFound if MergeMind does not know it.
func resolve(ctx context.Context, s *repository.Store, c *command) (*target, error) {
	in, err := s.InstallationByGitHubID(ctx, c.installationGitHubID)
	if err != nil {
		return nil, err
	}
	scope := repository.InstallationScope(in.ID)
	repo, err := s.RepositoryByGitHubID(ctx, scope, c.repo.ID)
	if err != nil {
		return nil, err
	}
	pr, err := s.PullRequestByNumber(ctx, scope, repo.ID, c.number)
	if err != nil {
		return nil, err
	}

	return &target{installation: in, repository: repo, pullRequest: pr}, nil
}

// prepareCommand checks, before the delivery transaction, that the commenter
// may run the command, and acknowledges it with a reaction.
func (p *Processor) prepareCommand(ctx context.Context, d *models.WebhookDelivery) (*prepared, error) {
	c, _, err := p.parseCommand(d)
	if err != nil || c == nil {
		return &prepared{}, err
	}

	t, err := resolve(ctx, p.store, c)
	if errors.Is(err, repository.ErrNotFound) {
		return &prepared{}, nil
	}
	if err != nil {
		return nil, err
	}
	if t.installation.Status != models.InstallationActive {
		return &prepared{}, nil
	}
	if c.name == cmdIgnore {
		// Only replies to MergeMind's own comments are commands.
		_, err := p.store.FindingByCommentID(ctx, t.pullRequest.ID, c.replyTo)
		if errors.Is(err, repository.ErrNotFound) {
			return &prepared{}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if p.app == nil {
		return nil, errNoApp
	}

	gh := p.app.Installation(c.installationGitHubID)
	permission, err := gh.GetPermission(ctx, c.repo.FullName, c.sender)
	if err != nil {
		return nil, err
	}
	if !github.CanWrite(permission) {
		return &prepared{}, nil
	}

	reaction := "eyes"
	if c.name == cmdIgnore {
		reaction = "+1"
	}
	if err := gh.AddReaction(ctx, c.repo.FullName, c.kind, c.commentID, reaction); err != nil {
		p.log.Warn("could not react to a command", "comment_id", c.commentID, "error", err)
	}

	return &prepared{commandAllowed: true}, nil
}

// reviewCommand starts a full review requested with "@mergemind review".
func (p *Processor) reviewCommand(ctx context.Context, tx *repository.Store, d *models.WebhookDelivery, prep *prepared) (outcome, error) {
	c, reason, err := p.parseCommand(d)
	if err != nil || c == nil {
		return ignored(reason), err
	}
	t, err := resolve(ctx, tx, c)
	if errors.Is(err, repository.ErrNotFound) {
		return ignored("unknown pull request"), nil
	}
	if err != nil {
		return outcome{}, err
	}
	if !prep.commandAllowed {
		return ignored("commenter cannot run commands"), nil
	}
	if reason := notReviewable(t.installation, t.repository, t.pullRequest, true); reason != "" {
		return outcome{status: models.DeliveryProcessed, reason: "no review: " + reason}, nil
	}

	_, err = review.StartReview(ctx, tx, t.scope(), t.pullRequest, models.TriggerComment)
	return processed, err
}

// ignoreCommand dismisses the finding behind a MergeMind comment, so later
// reviews do not raise it again.
func (p *Processor) ignoreCommand(ctx context.Context, tx *repository.Store, d *models.WebhookDelivery, prep *prepared) (outcome, error) {
	c, reason, err := p.parseCommand(d)
	if err != nil || c == nil {
		return ignored(reason), err
	}
	t, err := resolve(ctx, tx, c)
	if errors.Is(err, repository.ErrNotFound) {
		return ignored("unknown pull request"), nil
	}
	if err != nil {
		return outcome{}, err
	}
	f, err := tx.FindingByCommentID(ctx, t.pullRequest.ID, c.replyTo)
	if errors.Is(err, repository.ErrNotFound) {
		return ignored("not a reply to a MergeMind comment"), nil
	}
	if err != nil {
		return outcome{}, err
	}
	if !prep.commandAllowed {
		return ignored("commenter cannot run commands"), nil
	}

	return processed, tx.SetFindingStatus(ctx, f.ID, models.FindingResolved)
}
