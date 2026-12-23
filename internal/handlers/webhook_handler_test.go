package handlers

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/gin-gonic/gin"
)

const testSecret = "test-secret"

func newWebhookRouter(t *testing.T, store *repository.Store, secret string) *gin.Engine {
	t.Helper()
	return newWebhookRouterWithLogger(t, store, secret, slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
}

func newWebhookRouterWithLogger(t *testing.T, store *repository.Store, secret string, logger *slog.Logger) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router, err := NewRouter(RouterConfig{
		Log:           logger,
		Store:         store,
		WebhookSecret: secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	return router
}

func postWebhook(router http.Handler, body, signature, delivery, event string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	if signature != "" {
		req.Header.Set("X-Hub-Signature-256", signature)
	}
	if delivery != "" {
		req.Header.Set("X-GitHub-Delivery", delivery)
	}
	if event != "" {
		req.Header.Set("X-GitHub-Event", event)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// These cases are rejected before the database is used, so the store is
// never touched.
func TestWebhookRejectsBadRequests(t *testing.T) {
	store := repository.New(nil)
	body := `{"zen":"hi"}`
	tests := map[string]struct {
		router                     *gin.Engine
		body, sig, delivery, event string
		want                       int
	}{
		"not configured": {newWebhookRouter(t, nil, ""), body, github.Sign("", []byte(body)), "d", "ping", 503},
		"no signature":   {newWebhookRouter(t, store, testSecret), body, "", "d", "ping", 401},
		"bad signature":  {newWebhookRouter(t, store, testSecret), body, github.Sign("wrong", []byte(body)), "d", "ping", 401},
		"no delivery":    {newWebhookRouter(t, store, testSecret), body, github.Sign(testSecret, []byte(body)), "", "ping", 400},
		"no event":       {newWebhookRouter(t, store, testSecret), body, github.Sign(testSecret, []byte(body)), "d", "", 400},
		"long delivery":  {newWebhookRouter(t, store, testSecret), body, github.Sign(testSecret, []byte(body)), strings.Repeat("x", 101), "ping", 400},
		"invalid json":   {newWebhookRouter(t, store, testSecret), "{", github.Sign(testSecret, []byte("{")), "d", "ping", 400},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			rec := postWebhook(tt.router, tt.body, tt.sig, tt.delivery, tt.event)
			if rec.Code != tt.want {
				t.Errorf("got %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}

func TestWebhookRejectsOversizedBody(t *testing.T) {
	router := newWebhookRouter(t, repository.New(nil), testSecret)
	body := `{"x":"` + strings.Repeat("a", maxWebhookBody) + `"}`
	rec := postWebhook(router, body, github.Sign(testSecret, []byte(body)), "d", "ping")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("got %d, want 413", rec.Code)
	}
}
