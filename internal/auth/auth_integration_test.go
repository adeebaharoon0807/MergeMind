//go:build integration

package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
)

func TestSessionRoundTrip(t *testing.T) {
	client := testutil.OpenRedis(t, testutil.RedisOptions(t))
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	s, err := NewSessions(client, key)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	id, err := s.Create(ctx, &Session{UserID: 1, Login: "octo", Token: "ghu_secret_token"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, id)
	if err != nil || got.Token != "ghu_secret_token" || got.Login != "octo" {
		t.Fatalf("got %+v, %v", got, err)
	}

	// Neither the session ID nor the token is stored in the clear.
	keys := client.Keys(ctx, "mm:session:*").Val()
	if len(keys) != 1 || strings.Contains(keys[0], id) {
		t.Errorf("unexpected keys %v", keys)
	}
	if raw := client.Get(ctx, keys[0]).Val(); strings.Contains(raw, "ghu_secret_token") {
		t.Error("the token is stored in plain text")
	}

	if _, err := s.Get(ctx, id+"x"); !errors.Is(err, ErrNoSession) {
		t.Errorf("a tampered ID must not load a session, got %v", err)
	}

	// A copy under another key cannot be decrypted.
	other := client.Get(ctx, keys[0]).Val()
	client.Set(ctx, redisKey("forged"), other, time.Hour)
	if _, err := s.Get(ctx, "forged"); !errors.Is(err, ErrNoSession) {
		t.Errorf("a copied session must not load, got %v", err)
	}

	s.now = func() time.Time { return time.Now().Add(SessionLifetime + time.Minute) }
	if _, err := s.Get(ctx, id); !errors.Is(err, ErrNoSession) {
		t.Errorf("an expired session must not load, got %v", err)
	}
	s.now = time.Now

	if err := s.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, id); !errors.Is(err, ErrNoSession) {
		t.Errorf("a deleted session must not load, got %v", err)
	}
}

func TestStatesAreSingleUse(t *testing.T) {
	states := NewStates(testutil.OpenRedis(t, testutil.RedisOptions(t)))
	ctx := context.Background()

	state, err := states.Issue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		ok, err := states.Consume(ctx, state)
		if err != nil || ok != want {
			t.Errorf("use %d: got %v, %v, want %v", i, ok, err, want)
		}
	}
	if ok, _ := states.Consume(ctx, "never-issued"); ok {
		t.Error("an unknown state must be refused")
	}
}

func TestResolverMapsGitHubAccess(t *testing.T) {
	ctx := context.Background()
	store := repository.New(testutil.OpenDB(t, testutil.DatabaseURL(t)))
	client := testutil.OpenRedis(t, testutil.RedisOptions(t))
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	sessions, _ := NewSessions(client, key)

	// Two tenants; the user can see the first and one of its two repos.
	in := models.Installation{GitHubID: 1, AccountID: 1, AccountLogin: "acme", AccountType: "Organization"}
	if err := store.UpsertInstallation(ctx, &in); err != nil {
		t.Fatal(err)
	}
	visible := models.Repository{InstallationID: in.ID, GitHubID: 100, Name: "a", FullName: "acme/a"}
	hidden := models.Repository{InstallationID: in.ID, GitHubID: 101, Name: "b", FullName: "acme/b"}
	other := models.Installation{GitHubID: 2, AccountID: 2, AccountLogin: "evil", AccountType: "Organization"}
	for _, err := range []error{store.UpsertRepository(ctx, &visible), store.UpsertRepository(ctx, &hidden), store.UpsertInstallation(ctx, &other)} {
		if err != nil {
			t.Fatal(err)
		}
	}

	var calls atomic.Int32
	revoked := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user/installations", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if revoked {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Installation 3 is unknown to MergeMind and is left out.
		_ = json.NewEncoder(w).Encode(map[string]any{"installations": []map[string]any{{"id": 1}, {"id": 3}}})
	})
	mux.HandleFunc("GET /user/installations/1/repositories", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"repositories": []map[string]any{
			{"id": 100, "full_name": "acme/a", "permissions": map[string]bool{"push": true, "pull": true}},
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resolver := NewResolver(store, sessions, srv.URL, nil)
	sess := &Session{UserID: 1, Token: "ghu_x"}
	id, err := sessions.Create(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}

	access, err := resolver.Resolve(ctx, id, sess)
	if err != nil {
		t.Fatal(err)
	}
	if len(access.Installations) != 1 || access.Installations[0].InstallationID != in.ID {
		t.Fatalf("unexpected access %+v", access)
	}
	if _, level, ok := access.Repository(visible.ID); !ok || level != LevelWrite {
		t.Errorf("visible repo: %s %v", level, ok)
	}
	if _, _, ok := access.Repository(hidden.ID); ok {
		t.Error("a repository GitHub did not list must be hidden")
	}

	// The access is cached in the session.
	stored, err := sessions.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resolver.Resolve(ctx, id, stored); err != nil || calls.Load() != 1 {
		t.Errorf("cached access must not call GitHub again: %d calls, %v", calls.Load(), err)
	}

	// A revoked token ends the session.
	revoked = true
	stored.AccessAt = time.Now().Add(-time.Hour)
	if _, err := resolver.Resolve(ctx, id, stored); !errors.Is(err, ErrTokenRevoked) {
		t.Errorf("got %v, want ErrTokenRevoked", err)
	}
}
