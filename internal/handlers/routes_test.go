package handlers

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func newTestRouter(t *testing.T, logs *bytes.Buffer, checks map[string]Check) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router, err := NewRouter(RouterConfig{
		Log:    slog.New(slog.NewJSONHandler(logs, nil)),
		Checks: checks,
	})
	if err != nil {
		t.Fatal(err)
	}
	return router
}

func get(router http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func ok(context.Context) error { return nil }

func TestReadyWhenAllChecksPass(t *testing.T) {
	router := newTestRouter(t, &bytes.Buffer{}, map[string]Check{"postgres": ok, "redis": ok})
	if rec := get(router, "/readyz"); rec.Code != http.StatusOK {
		t.Errorf("got %d: %s", rec.Code, rec.Body)
	}
}

func TestReadyFailsWithoutLeakingDetails(t *testing.T) {
	var logs bytes.Buffer
	router := newTestRouter(t, &logs, map[string]Check{
		"postgres": func(context.Context) error { return errors.New("host db.internal refused") },
		"redis":    ok,
	})

	rec := get(router, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("got %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "db.internal") {
		t.Errorf("response leaks details: %s", rec.Body)
	}
	if !strings.Contains(logs.String(), "db.internal") {
		t.Error("failure details should be logged")
	}
	if rec := get(router, "/healthz"); rec.Code != http.StatusOK {
		t.Errorf("liveness got %d, want 200 while a dependency is down", rec.Code)
	}
}

func TestPanicReturnsJSONAndIsLogged(t *testing.T) {
	var logs bytes.Buffer
	router := newTestRouter(t, &logs, nil)
	router.GET("/boom", func(*gin.Context) { panic("kaboom") })

	rec := get(router, "/boom")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "kaboom") {
		t.Errorf("got %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), "kaboom") || !strings.Contains(logs.String(), `"status":500`) {
		t.Errorf("expected the panic and a 500 access log, got: %s", &logs)
	}
}

func TestAccessLogHasRequestIDAndNoQuery(t *testing.T) {
	var logs bytes.Buffer
	router := newTestRouter(t, &logs, nil)

	rec := get(router, "/missing?code=secret")
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d, want 404", rec.Code)
	}
	id := rec.Header().Get("X-Request-ID")
	if id == "" || !strings.Contains(logs.String(), id) {
		t.Errorf("request ID %q missing from log: %s", id, &logs)
	}
	if strings.Contains(logs.String(), "secret") {
		t.Errorf("query string was logged: %s", &logs)
	}
}

func TestDashboardUnavailableWithoutConfig(t *testing.T) {
	router := newTestRouter(t, &bytes.Buffer{}, nil)
	for _, path := range []string{"/api/v1/me", "/auth/github/login"} {
		if rec := get(router, path); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: got %d, want 503", path, rec.Code)
		}
	}
}

func TestWebhookPostRouteRegistered(t *testing.T) {
	router := newTestRouter(t, &bytes.Buffer{}, nil)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", nil)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("got %d, want 503 from the registered but unconfigured webhook route: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "Webhooks are not configured") {
		t.Errorf("request did not reach webhook handler: %s", rec.Body)
	}
}
