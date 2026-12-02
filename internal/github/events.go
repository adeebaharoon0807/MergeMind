package github

import "time"

// Only the fields MergeMind uses are decoded.

type Account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"` // "User" or "Organization"
}

type Installation struct {
	ID          int64      `json:"id"`
	Account     Account    `json:"account"`
	SuspendedAt *time.Time `json:"suspended_at"`
}

// Repository appears in API responses and events. Events about installations
// carry a shorter form without the owner or default branch.
type Repository struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	DefaultBranch string `json:"default_branch"`
}

type User struct {
	Login string `json:"login"`
	Type  string `json:"type"` // "User" or "Bot"
}

type Ref struct {
	Ref  string      `json:"ref"`
	SHA  string      `json:"sha"`
	Repo *Repository `json:"repo"` // nil when the fork was deleted
}

type PullRequest struct {
	Number            int       `json:"number"`
	Title             string    `json:"title"`
	State             string    `json:"state"` // "open" or "closed"
	Draft             bool      `json:"draft"`
	Merged            bool      `json:"merged"`
	User              User      `json:"user"`
	AuthorAssociation string    `json:"author_association"`
	Head              Ref       `json:"head"`
	Base              Ref       `json:"base"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// InstallationRef is the installation field of repository events.
type InstallationRef struct {
	ID int64 `json:"id"`
}

type InstallationEvent struct {
	Action       string       `json:"action"`
	Installation Installation `json:"installation"`
	Repositories []Repository `json:"repositories"`
}

type InstallationRepositoriesEvent struct {
	Action              string       `json:"action"`
	Installation        Installation `json:"installation"`
	RepositoriesAdded   []Repository `json:"repositories_added"`
	RepositoriesRemoved []Repository `json:"repositories_removed"`
}

type PullRequestEvent struct {
	Action       string          `json:"action"`
	Number       int             `json:"number"`
	PullRequest  PullRequest     `json:"pull_request"`
	Repository   Repository      `json:"repository"`
	Installation InstallationRef `json:"installation"`
}

// IsFork reports whether the head branch lives in another repository.
func (pr *PullRequest) IsFork() bool {
	return pr.Head.Repo == nil || pr.Base.Repo == nil || pr.Head.Repo.ID != pr.Base.Repo.ID
}

type IssueComment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User User   `json:"user"`
}

type Issue struct {
	Number int `json:"number"`
	// PullRequest is set only when the issue is a pull request.
	PullRequest *struct {
		URL string `json:"url"`
	} `json:"pull_request"`
}

// IssueCommentEvent covers conversation comments, including those on pull
// requests.
type IssueCommentEvent struct {
	Action       string          `json:"action"`
	Issue        Issue           `json:"issue"`
	Comment      IssueComment    `json:"comment"`
	Repository   Repository      `json:"repository"`
	Sender       User            `json:"sender"`
	Installation InstallationRef `json:"installation"`
}

type ReviewCommentPayload struct {
	ID          int64  `json:"id"`
	Body        string `json:"body"`
	User        User   `json:"user"`
	InReplyToID int64  `json:"in_reply_to_id"`
}

// PullRequestReviewCommentEvent covers inline comments, including replies to
// MergeMind's own comments.
type PullRequestReviewCommentEvent struct {
	Action       string               `json:"action"`
	Comment      ReviewCommentPayload `json:"comment"`
	PullRequest  PullRequest          `json:"pull_request"`
	Repository   Repository           `json:"repository"`
	Sender       User                 `json:"sender"`
	Installation InstallationRef      `json:"installation"`
}
