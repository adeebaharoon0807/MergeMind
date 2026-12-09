package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
)

func TestResolverRequiresGitHubAppAuthorization(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"You must authenticate with an access token authorized to a GitHub App in order to list installations"}`))
	}))
	defer server.Close()

	resolver := NewResolver(nil, nil, server.URL, nil)
	_, err := resolver.Resolve(context.Background(), "session", &Session{Token: "user-token"})
	if err != ErrAppAuthorizationRequired {
		t.Fatalf("got %v, want ErrAppAuthorizationRequired", err)
	}
}

func TestLevelOf(t *testing.T) {
	tests := []struct {
		p    github.RepoPermissions
		want Level
	}{
		{github.RepoPermissions{Admin: true}, LevelAdmin},
		{github.RepoPermissions{Maintain: true, Push: true}, LevelAdmin},
		{github.RepoPermissions{Push: true, Pull: true}, LevelWrite},
		{github.RepoPermissions{Triage: true}, LevelRead},
		{github.RepoPermissions{Pull: true}, LevelRead},
		{github.RepoPermissions{}, LevelNone},
	}
	for _, tt := range tests {
		if got := levelOf(tt.p); got != tt.want {
			t.Errorf("%+v: got %s, want %s", tt.p, got, tt.want)
		}
	}
}

func TestAccessLookups(t *testing.T) {
	a := &Access{Installations: []InstallationAccess{
		{InstallationID: 1, Status: "active", Repos: map[int64]Level{10: LevelRead, 11: LevelAdmin}},
		{InstallationID: 2, Status: "suspended", Repos: map[int64]Level{20: LevelWrite}},
	}}

	ia, level, ok := a.Repository(11)
	if !ok || ia.InstallationID != 1 || level != LevelAdmin {
		t.Errorf("got %v %s %v", ia, level, ok)
	}
	if _, _, ok := a.Repository(99); ok {
		t.Error("an unknown repository must not be visible")
	}
	if ia, ok := a.Installation(2); !ok || ia.Active() {
		t.Errorf("got %+v %v", ia, ok)
	}
	if _, ok := a.Installation(3); ok {
		t.Error("an unknown installation must not be visible")
	}
}
