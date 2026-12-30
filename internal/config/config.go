package config

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const (
	EnvDevelopment = "development"
	EnvStaging     = "staging"
	EnvProduction  = "production"
)

type Config struct {
	AppEnv          string
	LogLevel        slog.Level
	APIPort         int
	TrustedProxies  []string
	ShutdownTimeout time.Duration

	DatabaseURL string

	RedisAddr     string
	RedisPassword string

	WorkerConcurrency int
	ReviewConcurrency int

	// GitHub settings are optional here because every binary loads this
	// config. The API and worker call RequireGitHubWebhook and RequireGitHubApp.
	GitHubAppID         int64
	GitHubPrivateKey    *rsa.PrivateKey
	GitHubWebhookSecret string
	GitHubAPIURL        string
	// GitHubAppSlug is the App's URL name. Commands are "@<slug> review"
	// and its bot account is "<slug>[bot]".
	GitHubAppSlug string

	LLM LLMConfig

	Dashboard DashboardConfig
}

// DashboardConfig configures login and the product API. It is optional in
// development; the API calls RequireDashboard.
type DashboardConfig struct {
	ClientID     string
	ClientSecret string
	// WebURL is GitHub's web address, where users authorize the App.
	WebURL string
	// PublicURL is the API's external address, used for the OAuth callback.
	PublicURL string
	// Origin is the dashboard's origin, the only one allowed to call the API
	// from a browser.
	Origin string
	// SessionKey encrypts the GitHub tokens kept in sessions.
	SessionKey []byte
}

// Enabled reports whether login is configured.
func (d DashboardConfig) Enabled() bool {
	return d.ClientID != "" && d.ClientSecret != "" && d.PublicURL != "" && d.Origin != "" && len(d.SessionKey) == 32
}

// LLMConfig configures the review engine.
type LLMConfig struct {
	// APIKey is optional here; the worker calls RequireLLM.
	Provider string
	APIKey   string
	// BaseURL overrides the selected provider's API URL, for tests and proxies.
	BaseURL     string
	Model       string
	VerifyModel string
	Effort      string
	// Gemini limits are per worker process; concurrency is fixed at one.
	GeminiRequestsPerMinute int
	GeminiRequestsPerDay    int
	GeminiMaxRetries        int
	GroqRequestTokenBudget  int
	GroqTPMBudget           int
	// MonthlyBudgetMicroUSD is the default spending limit for each tenant.
	MonthlyBudgetMicroUSD int64
	// MaxDiffTokens caps how much of a pull request one run reviews.
	MaxDiffTokens int
}

func (c *Config) IsDevelopment() bool {
	return c.AppEnv == EnvDevelopment
}

// Load reads configuration from the environment and reports every problem at
// once. In development it also reads a .env file, which never overrides
// variables that are already set. Error messages never contain secret values.
func Load() (*Config, error) {
	appEnv := getEnv("APP_ENV", EnvDevelopment)
	if appEnv == EnvDevelopment {
		if err := godotenv.Load(); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("the .env file could not be read or parsed")
		}
		appEnv = getEnv("APP_ENV", EnvDevelopment)
	}

	var errs []error

	switch appEnv {
	case EnvDevelopment, EnvStaging, EnvProduction:
	default:
		errs = append(errs, fmt.Errorf("APP_ENV must be %s, %s or %s", EnvDevelopment, EnvStaging, EnvProduction))
	}

	cfg := &Config{
		AppEnv:         appEnv,
		TrustedProxies: splitList(os.Getenv("TRUSTED_PROXIES")),
		DatabaseURL:    os.Getenv("DATABASE_URL"),
		RedisAddr:      os.Getenv("REDIS_ADDR"),
		RedisPassword:  os.Getenv("REDIS_PASSWORD"),
	}

	if err := cfg.LogLevel.UnmarshalText([]byte(getEnv("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, errors.New("LOG_LEVEL must be debug, info, warn or error"))
	}

	port, err := strconv.Atoi(getEnv("API_PORT", "9090"))
	if err != nil || port < 1 || port > 65535 {
		errs = append(errs, errors.New("API_PORT must be a number from 1 to 65535"))
	}
	cfg.APIPort = port

	timeout, err := time.ParseDuration(getEnv("SHUTDOWN_TIMEOUT", "20s"))
	if err != nil || timeout <= 0 {
		errs = append(errs, errors.New("SHUTDOWN_TIMEOUT must be a positive duration such as 20s"))
	}
	cfg.ShutdownTimeout = timeout

	for _, setting := range []struct {
		key, fallback string
		target        *int
	}{
		{"WORKER_CONCURRENCY", "10", &cfg.WorkerConcurrency},
		{"REVIEW_CONCURRENCY", "5", &cfg.ReviewConcurrency},
	} {
		n, err := strconv.Atoi(getEnv(setting.key, setting.fallback))
		if err != nil || n < 1 || n > 100 {
			errs = append(errs, fmt.Errorf("%s must be a number from 1 to 100", setting.key))
		}
		*setting.target = n
	}

	if err := validateDatabaseURL(cfg.DatabaseURL); err != nil {
		errs = append(errs, err)
	}

	if cfg.RedisAddr == "" {
		errs = append(errs, errors.New("REDIS_ADDR is required"))
	} else if _, _, err := net.SplitHostPort(cfg.RedisAddr); err != nil {
		errs = append(errs, errors.New("REDIS_ADDR must look like host:port"))
	}

	errs = append(errs, cfg.loadGitHub()...)
	errs = append(errs, cfg.loadLLM()...)
	errs = append(errs, cfg.loadDashboard()...)

	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid configuration: %w", errors.Join(errs...))
	}

	return cfg, nil
}

func (c *Config) loadGitHub() []error {
	var errs []error

	c.GitHubWebhookSecret = os.Getenv("GITHUB_WEBHOOK_SECRET")
	c.GitHubAppSlug = getEnv("GITHUB_APP_SLUG", "mergemind")
	if !appSlug.MatchString(c.GitHubAppSlug) {
		errs = append(errs, errors.New("GITHUB_APP_SLUG must be the App's URL name: lowercase letters, digits and hyphens"))
	}
	c.GitHubAPIURL = strings.TrimRight(getEnv("GITHUB_API_URL", "https://api.github.com"), "/")
	if u, err := url.Parse(c.GitHubAPIURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		errs = append(errs, errors.New("GITHUB_API_URL must be an http or https URL"))
	}

	if raw := os.Getenv("GITHUB_APP_ID"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			errs = append(errs, errors.New("GITHUB_APP_ID must be a positive number"))
		}
		c.GitHubAppID = id
	}

	keyPEM := []byte(os.Getenv("GITHUB_PRIVATE_KEY"))
	if path := os.Getenv("GITHUB_PRIVATE_KEY_PATH"); path != "" {
		if len(keyPEM) > 0 {
			return append(errs, errors.New("set GITHUB_PRIVATE_KEY or GITHUB_PRIVATE_KEY_PATH, not both"))
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return append(errs, errors.New("GITHUB_PRIVATE_KEY_PATH could not be read"))
		}
		keyPEM = data
	}
	if len(keyPEM) > 0 {
		key, err := parsePrivateKey(keyPEM)
		if err != nil {
			errs = append(errs, err)
		}
		c.GitHubPrivateKey = key
	}

	return errs
}

const (
	defaultAnthropicModel         = "claude-opus-5-5"
	defaultGeminiModel            = "gemini-3.8-flash"
	defaultGroqModel              = "openai/gpt-oss-120b"
	defaultGroqRequestTokenBudget = 7000
	defaultGroqTPMBudget          = 7000
)

var appSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

func (c *Config) loadLLM() []error {
	var errs []error

	provider := getEnv("LLM_PROVIDER", "gemini")
	c.LLM = LLMConfig{Provider: provider, Effort: getEnv("LLM_EFFORT", "high")}

	switch provider {
	case "anthropic":
		c.LLM.APIKey = os.Getenv("LLM_API_KEY")
		c.LLM.BaseURL = os.Getenv("LLM_BASE_URL")
		c.LLM.Model = getEnv("LLM_MODEL", defaultAnthropicModel)
		c.LLM.VerifyModel = getEnv("LLM_VERIFY_MODEL", c.LLM.Model)
	case "gemini":
		c.LLM.APIKey = os.Getenv("GEMINI_API_KEY")
		c.LLM.BaseURL = os.Getenv("GEMINI_BASE_URL")
		c.LLM.Model = getEnv("GEMINI_MODEL", defaultGeminiModel)
		c.LLM.VerifyModel = getEnv("GEMINI_VERIFY_MODEL", c.LLM.Model)
		for _, setting := range []struct {
			key, fallback string
			min, max      int
			target        *int
		}{
			{"GEMINI_REQUESTS_PER_MINUTE", "3", 1, 3, &c.LLM.GeminiRequestsPerMinute},
			{"GEMINI_REQUESTS_PER_DAY", "20", 1, 20, &c.LLM.GeminiRequestsPerDay},
			{"GEMINI_MAX_RETRIES", "2", 0, 2, &c.LLM.GeminiMaxRetries},
		} {
			n, err := strconv.Atoi(getEnv(setting.key, setting.fallback))
			if err != nil || n < setting.min || n > setting.max {
				errs = append(errs, fmt.Errorf("%s must be between %d and %d", setting.key, setting.min, setting.max))
			}
			*setting.target = n
		}
	case "groq":
		c.LLM.APIKey = os.Getenv("GROQ_API_KEY")
		c.LLM.BaseURL = os.Getenv("GROQ_BASE_URL")
		c.LLM.Model = getEnv("GROQ_MODEL", defaultGroqModel)
		c.LLM.VerifyModel = getEnv("GROQ_VERIFY_MODEL", c.LLM.Model)
		n, err := strconv.Atoi(getEnv("GROQ_REQUEST_TOKEN_BUDGET", strconv.Itoa(defaultGroqRequestTokenBudget)))
		if err != nil || n < 3000 || n >= 8000 {
			errs = append(errs, errors.New("GROQ_REQUEST_TOKEN_BUDGET must be between 3000 and 7999"))
		}
		c.LLM.GroqRequestTokenBudget = n
		tpm, err := strconv.Atoi(getEnv("GROQ_TPM_BUDGET", strconv.Itoa(defaultGroqTPMBudget)))
		if err != nil || tpm < 1000 || tpm >= 8000 {
			errs = append(errs, errors.New("GROQ_TPM_BUDGET must be between 1000 and 7999"))
		}
		if n > tpm {
			errs = append(errs, errors.New("GROQ_REQUEST_TOKEN_BUDGET must not exceed GROQ_TPM_BUDGET"))
		}
		c.LLM.GroqTPMBudget = tpm
	default:
		errs = append(errs, errors.New("LLM_PROVIDER must be gemini, anthropic or groq"))
	}

	switch c.LLM.Effort {
	case "low", "medium", "high", "xhigh", "max":
	default:
		errs = append(errs, errors.New("LLM_EFFORT must be low, medium, high, xhigh or max"))
	}
	if provider == "gemini" && (c.LLM.Effort == "xhigh" || c.LLM.Effort == "max") {
		errs = append(errs, errors.New("LLM_EFFORT must be low, medium or high when LLM_PROVIDER is gemini"))
	}
	if provider == "groq" && (c.LLM.Effort == "xhigh" || c.LLM.Effort == "max") {
		errs = append(errs, errors.New("LLM_EFFORT must be low, medium or high when LLM_PROVIDER is groq"))
	}

	budget, err := strconv.ParseFloat(getEnv("LLM_MONTHLY_BUDGET_USD", "100"), 64)
	if err != nil || budget < 0 || budget > 1_000_000 {
		errs = append(errs, errors.New("LLM_MONTHLY_BUDGET_USD must be a number from 0 to 1000000"))
	}
	c.LLM.MonthlyBudgetMicroUSD = int64(budget * 1_000_000)

	tokens, err := strconv.Atoi(getEnv("REVIEW_MAX_DIFF_TOKENS", "200000"))
	if err != nil || tokens < 10_000 || tokens > 900_000 {
		errs = append(errs, errors.New("REVIEW_MAX_DIFF_TOKENS must be a number from 10000 to 900000"))
	}
	c.LLM.MaxDiffTokens = tokens

	baseURLKey := "LLM_BASE_URL"
	if provider == "gemini" {
		baseURLKey = "GEMINI_BASE_URL"
	} else if provider == "groq" {
		baseURLKey = "GROQ_BASE_URL"
	}
	if c.LLM.BaseURL != "" {
		if u, err := url.Parse(c.LLM.BaseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s must be an http or https URL", baseURLKey))
		}
	}

	return errs
}

func (c *Config) loadDashboard() []error {
	var errs []error

	c.Dashboard = DashboardConfig{
		ClientID:     os.Getenv("GITHUB_CLIENT_ID"),
		ClientSecret: os.Getenv("GITHUB_CLIENT_SECRET"),
		WebURL:       strings.TrimRight(getEnv("GITHUB_WEB_URL", "https://github.com"), "/"),
		PublicURL:    strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		Origin:       strings.TrimRight(os.Getenv("DASHBOARD_ORIGIN"), "/"),
	}

	for _, u := range []struct{ key, value string }{
		{"GITHUB_WEB_URL", c.Dashboard.WebURL},
		{"PUBLIC_URL", c.Dashboard.PublicURL},
		{"DASHBOARD_ORIGIN", c.Dashboard.Origin},
	} {
		if u.value == "" {
			continue
		}
		parsed, err := url.Parse(u.value)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
			errs = append(errs, fmt.Errorf("%s must be an http or https URL", u.key))
		}
	}
	if o := c.Dashboard.Origin; o != "" {
		// An origin is scheme, host and port only.
		if parsed, err := url.Parse(o); err == nil && (parsed.Path != "" || parsed.RawQuery != "") {
			errs = append(errs, errors.New("DASHBOARD_ORIGIN must be an origin such as https://app.example.com, without a path"))
		}
	}

	if raw := os.Getenv("SESSION_KEY"); raw != "" {
		key, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(key) != 32 {
			errs = append(errs, errors.New("SESSION_KEY must be 32 random bytes in base64; generate one with: openssl rand -base64 32"))
		} else {
			c.Dashboard.SessionKey = key
		}
	}

	return errs
}

// RequireDashboard reports missing login settings outside development. In
// development, login and the product API answer 503 without them.
func (c *Config) RequireDashboard() error {
	if c.IsDevelopment() || c.Dashboard.Enabled() {
		return nil
	}

	var missing []string
	for _, s := range []struct {
		key string
		ok  bool
	}{
		{"GITHUB_CLIENT_ID", c.Dashboard.ClientID != ""},
		{"GITHUB_CLIENT_SECRET", c.Dashboard.ClientSecret != ""},
		{"PUBLIC_URL", c.Dashboard.PublicURL != ""},
		{"DASHBOARD_ORIGIN", c.Dashboard.Origin != ""},
		{"SESSION_KEY", len(c.Dashboard.SessionKey) == 32},
	} {
		if !s.ok {
			missing = append(missing, s.key)
		}
	}

	return fmt.Errorf("invalid configuration: %s required", strings.Join(missing, ", "))
}

// RequireLLM reports a missing API key outside development.
func (c *Config) RequireLLM() error {
	if c.LLM.APIKey == "" && !c.IsDevelopment() {
		key := "GEMINI_API_KEY"
		if c.LLM.Provider == "anthropic" {
			key = "LLM_API_KEY"
		} else if c.LLM.Provider == "groq" {
			key = "GROQ_API_KEY"
		}
		return fmt.Errorf("invalid configuration: %s is required", key)
	}

	return nil
}

// parsePrivateKey accepts the PKCS#1 key GitHub issues and PKCS#8. Errors
// never contain key material.
func parsePrivateKey(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("the GitHub private key is not PEM encoded")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("the GitHub private key is not a valid RSA key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("the GitHub private key must be an RSA key")
	}

	return key, nil
}

// RequireGitHubWebhook reports a missing webhook secret outside development.
// In development the webhook endpoint answers 503 instead.
func (c *Config) RequireGitHubWebhook() error {
	if c.GitHubWebhookSecret == "" && !c.IsDevelopment() {
		return errors.New("invalid configuration: GITHUB_WEBHOOK_SECRET is required")
	}

	return nil
}

// RequireGitHubApp reports missing app credentials outside development.
func (c *Config) RequireGitHubApp() error {
	if c.IsDevelopment() {
		return nil
	}

	var errs []error
	if c.GitHubAppID == 0 {
		errs = append(errs, errors.New("GITHUB_APP_ID is required"))
	}
	if c.GitHubPrivateKey == nil {
		errs = append(errs, errors.New("GITHUB_PRIVATE_KEY or GITHUB_PRIVATE_KEY_PATH is required"))
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid configuration: %w", errors.Join(errs...))
	}

	return nil
}

// HasGitHubApp reports whether app credentials are configured.
func (c *Config) HasGitHubApp() bool {
	return c.GitHubAppID != 0 && c.GitHubPrivateKey != nil
}

func validateDatabaseURL(raw string) error {
	if raw == "" {
		return errors.New("DATABASE_URL is required")
	}

	// The url.Parse error is dropped on purpose: it includes the password.
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("DATABASE_URL is not a valid URL; percent-encode special characters in the password")
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return errors.New("DATABASE_URL must start with postgres:// or postgresql://")
	}
	if u.Hostname() == "" || strings.Trim(u.Path, "/") == "" {
		return errors.New("DATABASE_URL must include a host and a database name")
	}

	return nil
}

func getEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}

	return fallback
}

func splitList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}

	return out
}
