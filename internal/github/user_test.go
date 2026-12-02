package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExchangeCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/login/oauth/access_token" || r.Header.Get("Accept") != "application/json" {
			t.Errorf("unexpected request %s %s", r.URL.Path, r.Header.Get("Accept"))
		}
		_ = r.ParseForm()
		switch r.PostForm.Get("code") {
		case "good":
			if r.PostForm.Get("client_secret") != "s3cret" || r.PostForm.Get("redirect_uri") != "https://api/cb" {
				t.Errorf("unexpected form %v", r.PostForm)
			}
			_, _ = w.Write([]byte(`{"access_token":"ghu_x","expires_in":28800,"token_type":"bearer"}`))
		case "used":
			_, _ = w.Write([]byte(`{"error":"bad_verification_code","error_description":"The code passed is incorrect or expired."}`))
		default:
			_, _ = w.Write([]byte(`{"error":"incorrect_client_credentials"}`))
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	tok, err := ExchangeCode(ctx, nil, srv.URL, "Iv1.x", "s3cret", "good", "https://api/cb")
	if err != nil || tok.AccessToken != "ghu_x" || tok.ExpiresAt.IsZero() {
		t.Fatalf("got %+v, %v", tok, err)
	}
	if _, err := ExchangeCode(ctx, nil, srv.URL, "Iv1.x", "s3cret", "used", "https://api/cb"); !errors.Is(err, ErrBadVerificationCode) {
		t.Errorf("got %v, want ErrBadVerificationCode", err)
	}
	_, err = ExchangeCode(ctx, nil, srv.URL, "Iv1.x", "s3cret", "other", "https://api/cb")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v", err)
	}
}

func TestUserClient(t *testing.T) {
	mux := http.NewServeMux()
	var srvURL string
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer ghu_x" {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if auth(w, r) {
			_, _ = w.Write([]byte(`{"id":7,"login":"octo","avatar_url":"https://a/7"}`))
		}
	})
	mux.HandleFunc("GET /user/installations", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `<`+srvURL+`/user/installations?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`{"total_count":2,"installations":[{"id":1,"account":{"id":10,"login":"acme","type":"Organization"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"total_count":2,"installations":[{"id":2,"account":{"id":11,"login":"octo","type":"User"}}]}`))
	})
	mux.HandleFunc("GET /user/installations/1/repositories", func(w http.ResponseWriter, r *http.Request) {
		if auth(w, r) {
			_, _ = w.Write([]byte(`{"repositories":[{"id":100,"full_name":"acme/a","permissions":{"admin":false,"push":true,"pull":true}}]}`))
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL
	c := NewUserClient("ghu_x", srv.URL, nil)
	ctx := context.Background()

	u, err := c.GetUser(ctx)
	if err != nil || u.ID != 7 || u.Login != "octo" {
		t.Fatalf("got %+v, %v", u, err)
	}
	ins, err := c.ListUserInstallations(ctx)
	if err != nil || len(ins) != 2 || ins[1].Account.Login != "octo" {
		t.Fatalf("got %+v, %v", ins, err)
	}
	repos, err := c.ListUserInstallationRepos(ctx, 1)
	if err != nil || len(repos) != 1 || !repos[0].Permissions.Push || repos[0].Permissions.Admin || repos[0].FullName != "acme/a" {
		t.Errorf("got %+v, %v", repos, err)
	}

	if _, err := NewUserClient("expired", srv.URL, nil).GetUser(ctx); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("got %v, want ErrUnauthorized", err)
	}
}
