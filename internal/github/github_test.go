package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testKey = func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
}()

func TestJWTVerifies(t *testing.T) {
	app := NewApp(42, testKey, "https://api.github.com", nil)
	now := time.Unix(1_700_000_000, 0)
	app.now = func() time.Time { return now }

	jwt, err := app.JWT()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("want 3 parts, got %d", len(parts))
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testKey.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("signature does not verify: %v", err)
	}

	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Iat, Exp int64
		Iss      string
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Iss != "42" || claims.Iat != now.Unix()-60 || claims.Exp-claims.Iat > 600 {
		t.Errorf("bad claims %+v", claims)
	}
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"action":"opened"}`)
	good := Sign("s3cret", body)

	tests := map[string]struct {
		secret, header string
		want           bool
	}{
		"valid":        {"s3cret", good, true},
		"wrong secret": {"other", good, false},
		"no prefix":    {"s3cret", strings.TrimPrefix(good, "sha256="), false},
		"not hex":      {"s3cret", "sha256=zz", false},
		"missing":      {"s3cret", "", false},
		"empty secret": {"", Sign("", body), false},
	}
	for name, tt := range tests {
		if got := VerifySignature(tt.secret, body, tt.header); got != tt.want {
			t.Errorf("%s: got %v, want %v", name, got, tt.want)
		}
	}
	if VerifySignature("s3cret", []byte(`{"action":"closed"}`), good) {
		t.Error("a changed body must not verify")
	}
}

// fakeGitHub serves the token endpoint and whatever extra routes a test adds.
func fakeGitHub(t *testing.T, tokenCalls *atomic.Int32, mux *http.ServeMux) *httptest.Server {
	t.Helper()
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, `{"message":"no jwt"}`, http.StatusUnauthorized)
			return
		}
		n := tokenCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      fmt.Sprintf("tok-%s-%d", r.PathValue("id"), n),
			"expires_at": time.Now().Add(time.Hour),
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestListReposPaginatesAndCachesToken(t *testing.T) {
	var tokenCalls atomic.Int32
	mux := http.NewServeMux()
	var srvURL string
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token tok-7-1" {
			t.Errorf("unexpected auth %q", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/installation/repositories?per_page=100&page=2>; rel="next"`, srvURL))
			_, _ = w.Write([]byte(`{"repositories":[{"id":1,"full_name":"o/a"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"repositories":[{"id":2,"full_name":"o/b","default_branch":"main"}]}`))
	})
	srv := fakeGitHub(t, &tokenCalls, mux)
	srvURL = srv.URL

	client := NewApp(1, testKey, srv.URL, nil).Installation(7)
	for range 2 {
		repos, err := client.ListInstallationRepos(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(repos) != 2 || repos[1].DefaultBranch != "main" {
			t.Fatalf("unexpected repos %+v", repos)
		}
	}
	if n := tokenCalls.Load(); n != 1 {
		t.Errorf("token fetched %d times, want 1", n)
	}
}

func TestExpiringTokenIsReplaced(t *testing.T) {
	var tokenCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"repositories":[]}`))
	})
	srv := fakeGitHub(t, &tokenCalls, mux)

	app := NewApp(1, testKey, srv.URL, nil)
	client := app.Installation(7)
	if _, err := client.ListInstallationRepos(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 56 minutes later the token has less than the refresh margin left.
	app.now = func() time.Time { return time.Now().Add(56 * time.Minute) }
	if _, err := client.ListInstallationRepos(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := tokenCalls.Load(); n != 2 {
		t.Errorf("token fetched %d times, want 2", n)
	}
}

func TestErrorMapping(t *testing.T) {
	reset := time.Now().Add(90 * time.Second).Unix()
	tests := map[string]struct {
		status  int
		headers map[string]string
		body    string
		check   func(error) bool
	}{
		"not found":    {404, nil, `{"message":"Not Found"}`, func(err error) bool { return errors.Is(err, ErrNotFound) }},
		"unauthorized": {401, nil, `{}`, func(err error) bool { return errors.Is(err, ErrUnauthorized) }},
		"retry after": {429, map[string]string{"Retry-After": "30"}, `{}`, func(err error) bool {
			var rl *RateLimitError
			return errors.As(err, &rl) && rl.RetryAfter == 30*time.Second
		}},
		"primary limit": {403, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": fmt.Sprint(reset)}, `{}`, func(err error) bool {
			var rl *RateLimitError
			return errors.As(err, &rl) && rl.RetryAfter > 60*time.Second && rl.RetryAfter <= 92*time.Second
		}},
		"secondary limit": {403, nil, `{"message":"You have exceeded a secondary rate limit"}`, func(err error) bool {
			var rl *RateLimitError
			return errors.As(err, &rl) && rl.RetryAfter == time.Minute
		}},
		"forbidden": {403, nil, `{"message":"Resource not accessible by integration"}`, func(err error) bool {
			var api *APIError
			return errors.As(err, &api) && !api.Temporary() && strings.Contains(api.Message, "not accessible")
		}},
		"app user authorization required": {403, nil, `{"message":"You must authenticate with an access token authorized to a GitHub App in order to list installations"}`, func(err error) bool {
			return errors.Is(err, ErrAppAuthorizationRequired)
		}},
		"server error": {502, nil, `bad gateway`, func(err error) bool {
			var api *APIError
			return errors.As(err, &api) && api.Temporary()
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var tokenCalls atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tt.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			srv := fakeGitHub(t, &tokenCalls, mux)

			_, err := NewApp(1, testKey, srv.URL, nil).Installation(7).ListInstallationRepos(context.Background())
			if !tt.check(err) {
				t.Errorf("unexpected error %#v", err)
			}
		})
	}
}

func TestNextPageRefusesOtherHosts(t *testing.T) {
	if _, err := nextPage(`<https://evil.example/x?page=2>; rel="next"`, "https://api.github.com"); err == nil {
		t.Error("a link to another host must be refused")
	}
	got, err := nextPage(`<https://ghe.example/api/v3/installation/repositories?page=2>; rel="next", <x>; rel="last"`, "https://ghe.example/api/v3")
	if err != nil || got != "/installation/repositories?page=2" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, _ := nextPage(`<https://api.github.com/x?page=1>; rel="prev"`, "https://api.github.com"); got != "" {
		t.Errorf("no next link should give an empty path, got %q", got)
	}
}

func TestGetInstallationUsesJWT(t *testing.T) {
	var tokenCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"id":7,"account":{"id":9,"login":"acme","type":"Organization"}}`))
	})
	srv := fakeGitHub(t, &tokenCalls, mux)

	in, err := NewApp(1, testKey, srv.URL, nil).GetInstallation(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if in.Account.Login != "acme" || in.Account.Type != "Organization" {
		t.Errorf("unexpected installation %+v", in)
	}
}
