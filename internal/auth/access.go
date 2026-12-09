package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
)

// accessTTL is how long a user's access is trusted before asking GitHub
// again. A revoked permission takes at most this long to apply.
const accessTTL = 5 * time.Minute

// Level is what a user may do in a repository.
type Level int

const (
	LevelNone Level = iota
	// LevelRead sees reviews.
	LevelRead
	// LevelWrite can push, and may request reviews.
	LevelWrite
	// LevelAdmin administers or maintains, and may change settings.
	LevelAdmin
)

func levelOf(p github.RepoPermissions) Level {
	switch {
	case p.Admin || p.Maintain:
		return LevelAdmin
	case p.Push:
		return LevelWrite
	case p.Pull || p.Triage:
		return LevelRead
	}
	return LevelNone
}

func (l Level) String() string {
	return [...]string{"none", "read", "write", "admin"}[l]
}

// InstallationAccess is one tenant a user can see, and their repositories.
type InstallationAccess struct {
	InstallationID int64  `json:"installation_id"`
	GitHubID       int64  `json:"github_id"`
	AccountLogin   string `json:"account_login"`
	AccountType    string `json:"account_type"`
	Status         string `json:"status"`
	// Repos maps our repository IDs to the user's level.
	Repos map[int64]Level `json:"repos"`
}

// Scope limits queries to the repositories the user can see.
func (ia *InstallationAccess) Scope() repository.Scope {
	ids := make([]int64, 0, len(ia.Repos))
	for id, level := range ia.Repos {
		if level >= LevelRead {
			ids = append(ids, id)
		}
	}
	return repository.RepositoryScope(ia.InstallationID, ids...)
}

// Access is everything a user can see in MergeMind.
type Access struct {
	Installations []InstallationAccess `json:"installations"`
}

// Installation returns the user's access to one of our installations.
func (a *Access) Installation(installationID int64) (*InstallationAccess, bool) {
	for i := range a.Installations {
		if a.Installations[i].InstallationID == installationID {
			return &a.Installations[i], true
		}
	}
	return nil, false
}

// Repository returns the installation holding a repository and the user's
// level in it. ok is false if the user cannot see it.
func (a *Access) Repository(repositoryID int64) (ia *InstallationAccess, level Level, ok bool) {
	for i := range a.Installations {
		if l := a.Installations[i].Repos[repositoryID]; l >= LevelRead {
			return &a.Installations[i], l, true
		}
	}
	return nil, LevelNone, false
}

// ErrTokenRevoked means GitHub no longer accepts the user's token, so the
// session must end.
var ErrTokenRevoked = errors.New("GitHub token is no longer valid")

// ErrAppAuthorizationRequired means the user must authorize this GitHub App
// again before their session can access installations.
var ErrAppAuthorizationRequired = errors.New("GitHub App authorization is required")

// Resolver works out a session's access from GitHub and caches it.
type Resolver struct {
	store    *repository.Store
	sessions *Sessions
	apiURL   string
	http     *http.Client
}

func NewResolver(store *repository.Store, sessions *Sessions, apiURL string, httpClient *http.Client) *Resolver {
	return &Resolver{store: store, sessions: sessions, apiURL: apiURL, http: httpClient}
}

// Resolve returns the session's access, from the cache when it is recent.
func (r *Resolver) Resolve(ctx context.Context, sessionID string, sess *Session) (*Access, error) {
	if sess.Access != nil && time.Since(sess.AccessAt) < accessTTL {
		return sess.Access, nil
	}

	access, err := r.compute(ctx, sess.Token)
	if errors.Is(err, github.ErrUnauthorized) {
		return nil, ErrTokenRevoked
	}
	if errors.Is(err, github.ErrAppAuthorizationRequired) {
		return nil, ErrAppAuthorizationRequired
	}
	if err != nil {
		return nil, err
	}
	if err := r.sessions.SaveAccess(ctx, sessionID, sess, access); err != nil {
		return nil, err
	}

	return access, nil
}

// compute asks GitHub which installations and repositories the user can
// access, and keeps those MergeMind knows.
func (r *Resolver) compute(ctx context.Context, token string) (*Access, error) {
	gh := github.NewUserClient(token, r.apiURL, r.http)

	ghInstallations, err := gh.ListUserInstallations(ctx)
	if err != nil {
		return nil, fmt.Errorf("list user installations: %w", err)
	}
	ids := make([]int64, len(ghInstallations))
	for i, in := range ghInstallations {
		ids[i] = in.ID
	}
	stored, err := r.store.InstallationsByGitHubIDs(ctx, ids)
	if err != nil {
		return nil, err
	}

	access := &Access{Installations: []InstallationAccess{}}
	for _, in := range stored {
		ghRepos, err := gh.ListUserInstallationRepos(ctx, in.GitHubID)
		if errors.Is(err, github.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("list repositories of installation %d: %w", in.GitHubID, err)
		}

		levels := map[int64]Level{}
		repoIDs := make([]int64, 0, len(ghRepos))
		for _, repo := range ghRepos {
			levels[repo.ID] = levelOf(repo.Permissions)
			repoIDs = append(repoIDs, repo.ID)
		}
		repos, err := r.store.RepositoriesByGitHubIDs(ctx, in.ID, repoIDs)
		if err != nil {
			return nil, err
		}

		ia := InstallationAccess{
			InstallationID: in.ID, GitHubID: in.GitHubID, AccountLogin: in.AccountLogin,
			AccountType: in.AccountType, Status: string(in.Status), Repos: map[int64]Level{},
		}
		for _, repo := range repos {
			if l := levels[repo.GitHubID]; l >= LevelRead {
				ia.Repos[repo.ID] = l
			}
		}
		access.Installations = append(access.Installations, ia)
	}

	return access, nil
}

// Active reports whether the installation is active, as changes are only
// allowed then.
func (ia *InstallationAccess) Active() bool {
	return ia.Status == string(models.InstallationActive)
}
