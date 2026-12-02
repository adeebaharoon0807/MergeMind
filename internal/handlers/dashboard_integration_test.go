//go:build integration

package handlers

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/adeebaharoon0807/MergeMind/internal/auth"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/handlers/dto"
	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const origin = "https://app.example.com"

type dashEnv struct {
	t      *testing.T
	router http.Handler
	store  *repository.Store
	db     *gorm.DB

	a1, a2, b1 models.Repository
	runA, runB models.ReviewRun
	tenantA    models.Installation
}

// fakeGitHub serves OAuth, the user API and repository contents. Users:
// "admin" administers acme/a1, "pusher" can push to it. Neither sees acme/a2.
func serveGitHub(t *testing.T) string {
	t.Helper()
	users := map[string]struct {
		id    int64
		login string
		perms map[string]bool
	}{
		"tok-admin":  {1, "admin", map[string]bool{"admin": true, "push": true, "pull": true}},
		"tok-pusher": {2, "pusher", map[string]bool{"push": true, "pull": true}},
	}
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	user := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if _, ok := users[token]; !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return "", false
		}
		return token, true
	}
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.PostForm.Get("code")
		if code != "code-admin" && code != "code-pusher" {
			write(w, map[string]any{"error": "bad_verification_code"})
			return
		}
		write(w, map[string]any{"access_token": "tok-" + strings.TrimPrefix(code, "code-"), "expires_in": 28800})
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if tok, ok := user(w, r); ok {
			write(w, map[string]any{"id": users[tok].id, "login": users[tok].login, "avatar_url": "https://a/x"})
		}
	})
	mux.HandleFunc("GET /user/installations", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := user(w, r); ok {
			write(w, map[string]any{"installations": []map[string]any{{"id": 1}, {"id": 99}}})
		}
	})
	mux.HandleFunc("GET /user/installations/1/repositories", func(w http.ResponseWriter, r *http.Request) {
		if tok, ok := user(w, r); ok {
			write(w, map[string]any{"repositories": []map[string]any{{"id": 100, "full_name": "acme/a1", "permissions": users[tok].perms}}})
		}
	})
	// App endpoints, for reading .mergemind.yml.
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"token": "app-tok", "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("GET /repos/acme/a1/contents/.mergemind.yml", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"type": "file", "encoding": "base64",
			"content": base64.StdEncoding.EncodeToString([]byte("min_severity: high\n"))})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func newDashEnv(t *testing.T) *dashEnv {
	t.Helper()
	ctx := t.Context()
	db := testutil.OpenDB(t, testutil.DatabaseURL(t))
	store := repository.New(db)
	redis := testutil.OpenRedis(t, testutil.RedisOptions(t))
	ghURL := serveGitHub(t)

	sessionKey := make([]byte, 32)
	_, _ = rand.Read(sessionKey)
	sessions, err := auth.NewSessions(redis, sessionKey)
	if err != nil {
		t.Fatal(err)
	}
	appKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	gin.SetMode(gin.TestMode)
	router, err := NewRouter(RouterConfig{
		Log: log, Store: store,
		Dashboard: &Dashboard{
			Config: DashboardConfig{
				ClientID: "Iv1.test", ClientSecret: "secret", WebURL: ghURL, APIURL: ghURL,
				PublicURL: "https://api.example.com", Origin: origin, DefaultMonthlyBudgetMicroUSD: 100_000_000,
			},
			Store: store, Redis: redis, Sessions: sessions, States: auth.NewStates(redis),
			Resolver: auth.NewResolver(store, sessions, ghURL, nil),
			App:      github.NewApp(1, appKey, ghURL, nil), Log: log,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	e := &dashEnv{t: t, router: router, store: store, db: db}
	e.tenantA = models.Installation{GitHubID: 1, AccountID: 1, AccountLogin: "acme", AccountType: "Organization"}
	tenantB := models.Installation{GitHubID: 2, AccountID: 2, AccountLogin: "other", AccountType: "Organization"}
	e.must(store.UpsertInstallation(ctx, &e.tenantA))
	e.must(store.UpsertInstallation(ctx, &tenantB))
	e.a1 = models.Repository{InstallationID: e.tenantA.ID, GitHubID: 100, Name: "a1", FullName: "acme/a1", DefaultBranch: "main"}
	e.a2 = models.Repository{InstallationID: e.tenantA.ID, GitHubID: 101, Name: "a2", FullName: "acme/a2"}
	e.b1 = models.Repository{InstallationID: tenantB.ID, GitHubID: 200, Name: "b1", FullName: "other/b1"}
	for _, r := range []*models.Repository{&e.a1, &e.a2, &e.b1} {
		e.must(store.UpsertRepository(ctx, r))
	}
	e.runA = e.addRun(e.tenantA.ID, e.a1.ID, 7)
	e.runB = e.addRun(tenantB.ID, e.b1.ID, 1)
	e.must(store.ReplaceFindings(ctx, e.runA.ID, []models.Finding{
		{Path: "a.go", StartLine: 1, EndLine: 1, Category: "bug", Severity: "high", Confidence: 0.9, Title: "kept", Body: "b", Fingerprint: "1", Status: models.FindingCandidate},
		{Path: "a.go", StartLine: 2, EndLine: 2, Category: "bug", Severity: "low", Confidence: 0.2, Title: "rejected", Body: "b", Fingerprint: "2", Status: models.FindingRejected},
	}))
	return e
}

func (e *dashEnv) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *dashEnv) addRun(installationID, repoID int64, number int) models.ReviewRun {
	e.t.Helper()
	ctx := e.t.Context()
	pr := models.PullRequest{RepositoryID: repoID, Number: number, Title: "Change", AuthorLogin: "dev", HeadSHA: "h",
		BaseSHA: "b", BaseRef: "main", State: models.PullRequestOpen, GitHubUpdatedAt: time.Now()}
	_, err := e.store.UpsertPullRequest(ctx, &pr)
	e.must(err)
	run := models.ReviewRun{PullRequestID: pr.ID, HeadSHA: "h", Trigger: models.TriggerOpened}
	_, err = e.store.CreateRun(ctx, repository.InstallationScope(installationID), &run)
	e.must(err)
	return run
}

type response struct {
	*httptest.ResponseRecorder
}

func (r response) decode(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body.Bytes(), v); err != nil {
		t.Fatalf("decode %s: %v", r.Body, err)
	}
}

// do sends a request as the dashboard would, with the session cookie.
func (e *dashEnv) do(method, path, body string, cookie *http.Cookie, headers ...string) response {
	e.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Origin", origin)
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			req.Header.Del(headers[i])
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return response{rec}
}

// login completes the OAuth flow and returns the session cookie.
func (e *dashEnv) login(code string) *http.Cookie {
	e.t.Helper()
	res := e.do(http.MethodGet, "/auth/github/login", "", nil)
	if res.Code != http.StatusFound {
		e.t.Fatalf("login: got %d", res.Code)
	}
	loc, _ := url.Parse(res.Header().Get("Location"))
	state := loc.Query().Get("state")

	res = e.do(http.MethodGet, "/auth/github/callback?code="+code+"&state="+state, "", nil)
	if res.Code != http.StatusFound || res.Header().Get("Location") != origin+"/" {
		e.t.Fatalf("callback: got %d %s", res.Code, res.Body)
	}
	for _, c := range res.Result().Cookies() {
		if c.Name == middleware.SessionCookie {
			return c
		}
	}
	e.t.Fatal("no session cookie")
	return nil
}

func TestLoginFlow(t *testing.T) {
	e := newDashEnv(t)

	res := e.do(http.MethodGet, "/auth/github/login", "", nil)
	loc, _ := url.Parse(res.Header().Get("Location"))
	if !strings.HasSuffix(loc.Path, "/login/oauth/authorize") || loc.Query().Get("client_id") != "Iv1.test" ||
		loc.Query().Get("redirect_uri") != "https://api.example.com/auth/github/callback" || loc.Query().Get("state") == "" {
		t.Fatalf("unexpected redirect %s", loc)
	}
	state := loc.Query().Get("state")
	res = e.do(http.MethodGet, "/auth/github/callback?code=code-admin&state="+state, "", nil)
	var cookie *http.Cookie
	for _, c := range res.Result().Cookies() {
		if c.Name == middleware.SessionCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge != int(auth.SessionLifetime.Seconds()) {
		t.Fatalf("unexpected cookie %+v", cookie)
	}

	// A state works once.
	if res := e.do(http.MethodGet, "/auth/github/callback?code=code-admin&state="+state, "", nil); res.Code != http.StatusBadRequest {
		t.Errorf("a reused state must be refused, got %d", res.Code)
	}

	var me dto.Me
	res = e.do(http.MethodGet, "/api/v1/me", "", cookie)
	res.decode(t, &me)
	if res.Code != http.StatusOK || me.User.Login != "admin" || len(me.Installations) != 1 || me.Installations[0].RepositoryCount != 1 {
		t.Errorf("unexpected me %d %+v", res.Code, me)
	}

	if res := e.do(http.MethodPost, "/auth/logout", "", cookie); res.Code != http.StatusNoContent {
		t.Fatalf("logout: got %d", res.Code)
	}
	if res := e.do(http.MethodGet, "/api/v1/me", "", cookie); res.Code != http.StatusUnauthorized {
		t.Errorf("a logged-out session must be refused, got %d", res.Code)
	}
	if res := e.do(http.MethodGet, "/api/v1/me", "", &http.Cookie{Name: middleware.SessionCookie, Value: "forged"}); res.Code != http.StatusUnauthorized {
		t.Errorf("a forged session must be refused, got %d", res.Code)
	}
	if res := e.do(http.MethodGet, "/auth/github/callback?error=access_denied", "", nil); res.Header().Get("Location") != origin+"/?login_error=access_denied" {
		t.Errorf("a declined login must return to the dashboard, got %s", res.Header().Get("Location"))
	}
}

func TestOnlyVisibleDataIsServed(t *testing.T) {
	e := newDashEnv(t)
	cookie := e.login("code-admin")

	var repos []dto.Repository
	res := e.do(http.MethodGet, "/api/v1/repos", "", cookie)
	res.decode(t, &repos)
	if len(repos) != 1 || repos[0].ID != e.a1.ID || repos[0].Permission != "admin" || repos[0].LastRun == nil || repos[0].LastRun.ID != e.runA.ID {
		t.Fatalf("unexpected repos %+v", repos)
	}

	for _, path := range []string{
		fmt.Sprintf("/api/v1/repos/%d", e.a2.ID),      // same tenant, not visible to the user
		fmt.Sprintf("/api/v1/repos/%d", e.b1.ID),      // another tenant
		fmt.Sprintf("/api/v1/runs/%d", e.runB.ID),     // another tenant's run
		fmt.Sprintf("/api/v1/repos/%d/runs", e.b1.ID), // another tenant's history
		"/api/v1/installations/999/usage",
	} {
		if res := e.do(http.MethodGet, path, "", cookie); res.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", path, res.Code)
		}
	}

	var run dto.RunDetail
	res = e.do(http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", e.runA.ID), "", cookie)
	res.decode(t, &run)
	if res.Code != http.StatusOK || len(run.Findings) != 1 || run.Findings[0].Title != "kept" || run.PullRequest.Number != 7 {
		t.Errorf("unexpected run %d %+v", res.Code, run)
	}
	res = e.do(http.MethodGet, fmt.Sprintf("/api/v1/runs/%d?include_rejected=true", e.runA.ID), "", cookie)
	res.decode(t, &run)
	if len(run.Findings) != 2 {
		t.Errorf("rejected findings must be shown on request, got %d", len(run.Findings))
	}
}

func TestRunsPagination(t *testing.T) {
	e := newDashEnv(t)
	for range 2 {
		e.addRun(e.tenantA.ID, e.a1.ID, 7)
	}
	cookie := e.login("code-admin")

	var seen []int64
	cursor := ""
	for page := 0; page < 5; page++ {
		path := fmt.Sprintf("/api/v1/repos/%d/runs?limit=2", e.a1.ID)
		if cursor != "" {
			path += "&before=" + cursor
		}
		var p dto.Page[dto.RunSummary]
		e.do(http.MethodGet, path, "", cookie).decode(t, &p)
		for _, r := range p.Items {
			seen = append(seen, r.ID)
		}
		if p.NextCursor == nil {
			break
		}
		cursor = *p.NextCursor
	}
	if len(seen) != 3 || seen[0] <= seen[1] || seen[1] <= seen[2] {
		t.Errorf("want 3 runs newest first, got %v", seen)
	}
}

func TestUpdateRepository(t *testing.T) {
	e := newDashEnv(t)
	path := fmt.Sprintf("/api/v1/repos/%d", e.a1.ID)

	pusher := e.login("code-pusher")
	if res := e.do(http.MethodPatch, path, `{"enabled":false}`, pusher); res.Code != http.StatusForbidden {
		t.Errorf("a pusher must not change settings, got %d", res.Code)
	}

	admin := e.login("code-admin")
	var verr dto.ValidationError
	res := e.do(http.MethodPatch, path, `{"settings":{"max_comments":500,"colour":"red"}}`, admin)
	res.decode(t, &verr)
	if res.Code != http.StatusUnprocessableEntity || len(verr.Fields) != 2 {
		t.Errorf("invalid settings: got %d %+v", res.Code, verr)
	}
	if res := e.do(http.MethodPatch, path, `{"enabled":false,"extra":1}`, admin); res.Code != http.StatusBadRequest {
		t.Errorf("an unknown top-level field must be refused, got %d", res.Code)
	}
	for _, o := range []string{"https://evil.example.com", ""} {
		if res := e.do(http.MethodPatch, path, `{"enabled":false}`, admin, "Origin", o); res.Code != http.StatusForbidden {
			t.Errorf("origin %q: got %d, want 403", o, res.Code)
		}
	}

	var detail dto.RepositoryDetail
	res = e.do(http.MethodPatch, path, `{"enabled":false,"settings":{"max_comments":3,"min_severity":"low"}}`, admin)
	res.decode(t, &detail)
	if res.Code != http.StatusOK || detail.Enabled || detail.Settings.Dashboard["max_comments"] != float64(3) {
		t.Fatalf("unexpected update %d %+v", res.Code, detail)
	}
	// The repository's file wins over the dashboard.
	values := detail.Settings.Values.(map[string]any)
	if detail.Settings.File.Status != "found" || values["min_severity"] != "high" || detail.Settings.Sources["min_severity"] != "file" ||
		values["max_comments"] != float64(3) || detail.Settings.Sources["max_comments"] != "dashboard" ||
		detail.Settings.Sources["min_confidence"] != "default" {
		t.Errorf("unexpected effective settings %+v", detail.Settings)
	}

	// A null resets a setting.
	var reset dto.RepositoryDetail
	e.do(http.MethodPatch, path, `{"settings":{"max_comments":null}}`, admin).decode(t, &reset)
	if _, ok := reset.Settings.Dashboard["max_comments"]; ok || reset.Settings.Dashboard["min_severity"] != "low" {
		t.Errorf("a null must remove only that setting, got %+v", reset.Settings.Dashboard)
	}

	events, err := e.store.AuditEvents(t.Context(), e.tenantA.ID, 10)
	e.must(err)
	if len(events) != 2 || events[0].Action != models.AuditRepositoryUpdated || !bytes.Contains(events[1].Details, []byte(`"after": false`)) {
		t.Errorf("unexpected audit events %+v", events)
	}
}

func TestRequestReview(t *testing.T) {
	e := newDashEnv(t)
	path := fmt.Sprintf("/api/v1/repos/%d/pulls/7/reviews", e.a1.ID)
	pusher := e.login("code-pusher")

	var started dto.ReviewStarted
	res := e.do(http.MethodPost, path, "", pusher)
	res.decode(t, &started)
	if res.Code != http.StatusAccepted {
		t.Fatalf("got %d %s", res.Code, res.Body)
	}
	var run models.ReviewRun
	e.must(e.db.First(&run, started.RunID).Error)
	if run.Trigger != models.TriggerAPI || run.Status != models.RunQueued {
		t.Errorf("unexpected run %+v", run)
	}
	var old models.ReviewRun
	e.must(e.db.First(&old, e.runA.ID).Error)
	if old.Status != models.RunSuperseded {
		t.Errorf("the earlier run must be superseded, got %s", old.Status)
	}
	var tasks int64
	e.must(e.db.Model(&models.OutboxMessage{}).Where("task_type = ?", string(queue.TaskRunReview)).Count(&tasks).Error)
	if tasks != 1 {
		t.Errorf("want one review task, got %d", tasks)
	}

	if res := e.do(http.MethodPost, fmt.Sprintf("/api/v1/repos/%d/pulls/999/reviews", e.a1.ID), "", pusher); res.Code != http.StatusNotFound {
		t.Errorf("an unknown pull request: got %d", res.Code)
	}

	e.must(e.db.Model(&models.Repository{}).Where("id = ?", e.a1.ID).Update("enabled", false).Error)
	if res := e.do(http.MethodPost, path, "", pusher); res.Code != http.StatusConflict {
		t.Errorf("a disabled repository: got %d", res.Code)
	}

	// 20 requests an hour; three were made above.
	e.must(e.db.Model(&models.Repository{}).Where("id = ?", e.a1.ID).Update("enabled", true).Error)
	codes := map[int]int{}
	for range 18 {
		codes[e.do(http.MethodPost, path, "", pusher).Code]++
	}
	if codes[http.StatusAccepted] != 17 || codes[http.StatusTooManyRequests] != 1 {
		t.Errorf("unexpected rate limiting %v", codes)
	}
}

func TestUsage(t *testing.T) {
	e := newDashEnv(t)
	cookie := e.login("code-admin")
	ok, err := e.store.ReserveBudget(t.Context(), e.tenantA.ID, e.runA.ID, 1500, 50_000_000)
	e.must(err)
	if !ok {
		t.Fatal("reservation refused")
	}

	var usage dto.Usage
	res := e.do(http.MethodGet, fmt.Sprintf("/api/v1/installations/%d/usage", e.tenantA.ID), "", cookie)
	res.decode(t, &usage)
	if res.Code != http.StatusOK || usage.Current.Limit.USD != "50.00" || usage.Current.Reserved.MicroUSD != 1500 ||
		usage.Current.Period != time.Now().UTC().Format("2006-01") || len(usage.History) != 1 {
		t.Errorf("unexpected usage %d %+v", res.Code, usage)
	}
}

func TestCORS(t *testing.T) {
	e := newDashEnv(t)

	res := e.do(http.MethodOptions, "/api/v1/repos", "", nil, "Access-Control-Request-Method", "PATCH")
	if res.Code != http.StatusNoContent || res.Header().Get("Access-Control-Allow-Origin") != origin ||
		res.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Errorf("unexpected preflight %d %v", res.Code, res.Header())
	}
	res = e.do(http.MethodGet, "/api/v1/repos", "", nil, "Origin", "https://evil.example.com")
	if res.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("another origin must get no CORS headers")
	}
}
