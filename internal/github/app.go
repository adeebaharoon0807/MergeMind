// Package github talks to the GitHub REST API as a GitHub App.
//
// The App authenticates with a short-lived JWT signed by its private key and
// exchanges it for installation tokens, which act on one tenant's
// repositories. Tokens are cached in memory and never logged.
package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout = 30 * time.Second
	// GitHub rejects app JWTs that live longer than 10 minutes.
	jwtLifetime = 9 * time.Minute
	// Allows for clock drift between us and GitHub.
	jwtBackdate = 60 * time.Second
	// A token is replaced this long before it expires, so a request that
	// starts with it does not fail halfway.
	tokenRefreshMargin = 5 * time.Minute
)

// App is a GitHub App. It is safe for concurrent use.
type App struct {
	id      int64
	key     *rsa.PrivateKey
	baseURL string
	http    *http.Client
	now     func() time.Time

	mu     sync.Mutex
	tokens map[int64]installationToken
}

type installationToken struct {
	value     string
	expiresAt time.Time
}

// NewApp returns an App. A nil httpClient uses one with a 30 second timeout.
func NewApp(id int64, key *rsa.PrivateKey, baseURL string, httpClient *http.Client) *App {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}

	return &App{
		id:      id,
		key:     key,
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    httpClient,
		now:     time.Now,
		tokens:  map[int64]installationToken{},
	}
}

// JWT returns a token that authenticates as the App itself.
func (a *App) JWT() (string, error) {
	now := a.now()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-jwtBackdate).Unix(),
		"exp": now.Add(jwtLifetime).Unix(),
		"iss": strconv.FormatInt(a.id, 10),
	})
	if err != nil {
		return "", err
	}

	signingInput := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign app JWT: %w", err)
	}

	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// appClient authenticates as the App, for /app endpoints.
func (a *App) appClient() *Client {
	return &Client{baseURL: a.baseURL, http: a.http, auth: func(context.Context) (string, error) {
		jwt, err := a.JWT()
		return "Bearer " + jwt, err
	}}
}

// Installation returns a client that acts as one installation.
func (a *App) Installation(installationID int64) *Client {
	return &Client{baseURL: a.baseURL, http: a.http, auth: func(ctx context.Context) (string, error) {
		token, err := a.installationToken(ctx, installationID)
		return "token " + token, err
	}}
}

// GetInstallation returns an installation by its GitHub ID.
func (a *App) GetInstallation(ctx context.Context, installationID int64) (*Installation, error) {
	var in Installation
	err := a.appClient().do(ctx, http.MethodGet, fmt.Sprintf("/app/installations/%d", installationID), nil, &in)
	if err != nil {
		return nil, err
	}

	return &in, nil
}

func (a *App) installationToken(ctx context.Context, installationID int64) (string, error) {
	a.mu.Lock()
	cached, ok := a.tokens[installationID]
	a.mu.Unlock()
	if ok && a.now().Add(tokenRefreshMargin).Before(cached.expiresAt) {
		return cached.value, nil
	}

	// Two goroutines may both fetch a token. That is harmless and simpler than
	// holding the lock across a network call.
	var resp struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if err := a.appClient().do(ctx, http.MethodPost, path, nil, &resp); err != nil {
		return "", fmt.Errorf("create installation token: %w", err)
	}

	a.mu.Lock()
	a.tokens[installationID] = installationToken{value: resp.Token, expiresAt: resp.ExpiresAt}
	a.mu.Unlock()

	return resp.Token, nil
}

// ForgetInstallation drops a cached token, for example after the installation
// was deleted.
func (a *App) ForgetInstallation(installationID int64) {
	a.mu.Lock()
	delete(a.tokens, installationID)
	a.mu.Unlock()
}
