package config

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func setValid(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir()) // no .env file here
	for key, value := range map[string]string{
		"APP_ENV":          "production",
		"LOG_LEVEL":        "",
		"API_PORT":         "",
		"TRUSTED_PROXIES":  "",
		"SHUTDOWN_TIMEOUT": "",
		"DATABASE_URL":     "postgres://u:p@localhost:5432/db?sslmode=disable",
		"REDIS_ADDR":       "localhost:6379",
		"REDIS_PASSWORD":   "",

		"WORKER_CONCURRENCY": "",
		"REVIEW_CONCURRENCY": "",

		"GITHUB_APP_ID":           "",
		"GITHUB_PRIVATE_KEY":      "",
		"GITHUB_PRIVATE_KEY_PATH": "",
		"GITHUB_WEBHOOK_SECRET":   "",
		"GITHUB_API_URL":          "",
		"GITHUB_APP_SLUG":         "",

		"LLM_API_KEY":                "",
		"LLM_PROVIDER":               "",
		"LLM_BASE_URL":               "",
		"LLM_MODEL":                  "",
		"LLM_VERIFY_MODEL":           "",
		"LLM_EFFORT":                 "",
		"GEMINI_API_KEY":             "",
		"GEMINI_BASE_URL":            "",
		"GEMINI_MODEL":               "",
		"GEMINI_VERIFY_MODEL":        "",
		"GEMINI_REQUESTS_PER_MINUTE": "",
		"GEMINI_REQUESTS_PER_DAY":    "",
		"GEMINI_MAX_RETRIES":         "",
		"GROQ_API_KEY":               "",
		"GROQ_BASE_URL":              "",
		"GROQ_MODEL":                 "",
		"GROQ_VERIFY_MODEL":          "",
		"GROQ_REQUEST_TOKEN_BUDGET":  "",
		"GROQ_TPM_BUDGET":            "",
		"LLM_MONTHLY_BUDGET_USD":     "",
		"REVIEW_MAX_DIFF_TOKENS":     "",

		"GITHUB_CLIENT_ID":     "",
		"GITHUB_CLIENT_SECRET": "",
		"GITHUB_WEB_URL":       "",
		"PUBLIC_URL":           "",
		"DASHBOARD_ORIGIN":     "",
		"SESSION_KEY":          "",
	} {
		t.Setenv(key, value)
	}
}

func TestLoadDefaults(t *testing.T) {
	setValid(t)
	t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8, 127.0.0.1")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIPort != 9090 || cfg.LogLevel != slog.LevelInfo || cfg.ShutdownTimeout != 20*time.Second ||
		cfg.WorkerConcurrency != 10 || cfg.ReviewConcurrency != 5 {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[1] != "127.0.0.1" {
		t.Errorf("unexpected proxies: %v", cfg.TrustedProxies)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	tests := map[string]struct{ key, value, want string }{
		"env":              {"APP_ENV", "prod", "APP_ENV"},
		"log level":        {"LOG_LEVEL", "loud", "LOG_LEVEL"},
		"port text":        {"API_PORT", "abc", "API_PORT"},
		"port range":       {"API_PORT", "70000", "API_PORT"},
		"timeout":          {"SHUTDOWN_TIMEOUT", "-1s", "SHUTDOWN_TIMEOUT"},
		"missing database": {"DATABASE_URL", "", "DATABASE_URL is required"},
		"database scheme":  {"DATABASE_URL", "mysql://u:p@h/db", "must start with"},
		"database name":    {"DATABASE_URL", "postgres://u:p@h", "database name"},
		"missing redis":    {"REDIS_ADDR", "", "REDIS_ADDR is required"},
		"redis port":       {"REDIS_ADDR", "localhost", "host:port"},
		"workers":          {"WORKER_CONCURRENCY", "0", "WORKER_CONCURRENCY"},
		"reviews":          {"REVIEW_CONCURRENCY", "many", "REVIEW_CONCURRENCY"},
		"llm provider":     {"LLM_PROVIDER", "unknown", "LLM_PROVIDER"},
		"app id":           {"GITHUB_APP_ID", "abc", "GITHUB_APP_ID"},
		"github url":       {"GITHUB_API_URL", "ftp://x", "GITHUB_API_URL"},
		"key not pem":      {"GITHUB_PRIVATE_KEY", "secret-material", "not PEM"},
		"key path":         {"GITHUB_PRIVATE_KEY_PATH", "/does/not/exist", "could not be read"},
		"effort":           {"LLM_EFFORT", "extreme", "LLM_EFFORT"},
		"app slug":         {"GITHUB_APP_SLUG", "Merge Mind", "GITHUB_APP_SLUG"},
		"public url":       {"PUBLIC_URL", "localhost:9090", "PUBLIC_URL"},
		"origin path":      {"DASHBOARD_ORIGIN", "https://app.example.com/home", "without a path"},
		"session key":      {"SESSION_KEY", "c2hvcnQ=", "SESSION_KEY"},
		"budget":           {"LLM_MONTHLY_BUDGET_USD", "-1", "LLM_MONTHLY_BUDGET_USD"},
		"diff tokens":      {"REVIEW_MAX_DIFF_TOKENS", "5", "REVIEW_MAX_DIFF_TOKENS"},
		"llm url":          {"GEMINI_BASE_URL", "nope", "GEMINI_BASE_URL"},
		"gemini effort":    {"LLM_EFFORT", "xhigh", "when LLM_PROVIDER is gemini"},
		"gemini rpm":       {"GEMINI_REQUESTS_PER_MINUTE", "4", "between 1 and 3"},
		"gemini rpd":       {"GEMINI_REQUESTS_PER_DAY", "21", "between 1 and 20"},
		"gemini retries":   {"GEMINI_MAX_RETRIES", "3", "between 0 and 2"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			setValid(t)
			t.Setenv(tt.key, tt.value)
			if _, err := Load(); err == nil || (tt.want != "" && !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("got error %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadReportsAllProblems(t *testing.T) {
	setValid(t)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("REDIS_ADDR", "")

	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "REDIS_ADDR") {
		t.Errorf("expected both problems, got %v", err)
	}
}

func TestLoadDoesNotLeakPassword(t *testing.T) {
	setValid(t)
	t.Setenv("DATABASE_URL", "postgres://u:hunter2%zz@localhost/db")

	_, err := Load()
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error leaks the password: %v", err)
	}
}

func testKeyPEM(t *testing.T, pkcs8 bool) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		block = &pem.Block{Type: "PRIVATE KEY", Bytes: der}
	}
	return string(pem.EncodeToMemory(block))
}

func TestLoadGitHubKey(t *testing.T) {
	for _, pkcs8 := range []bool{false, true} {
		setValid(t)
		t.Setenv("GITHUB_APP_ID", "42")
		t.Setenv("GITHUB_PRIVATE_KEY", testKeyPEM(t, pkcs8))

		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.HasGitHubApp() || cfg.GitHubAppID != 42 || cfg.GitHubAPIURL != "https://api.github.com" {
			t.Errorf("pkcs8=%v: unexpected config %+v", pkcs8, cfg)
		}
		if err := cfg.RequireGitHubApp(); err != nil {
			t.Error(err)
		}
	}
}

func TestLoadGitHubKeyFromFile(t *testing.T) {
	setValid(t)
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, []byte(testKeyPEM(t, false)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_PRIVATE_KEY_PATH", path)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHubPrivateKey == nil {
		t.Error("key was not loaded")
	}

	t.Setenv("GITHUB_PRIVATE_KEY", "x")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("got %v, want a both-set error", err)
	}
}

func TestBadKeyIsNotLeaked(t *testing.T) {
	setValid(t)
	t.Setenv("GITHUB_PRIVATE_KEY", "-----BEGIN RSA PRIVATE KEY-----\nc2VjcmV0LW1hdGVyaWFs\n-----END RSA PRIVATE KEY-----\n")

	_, err := Load()
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "c2VjcmV0") {
		t.Errorf("error leaks the key: %v", err)
	}
}

func TestGitHubRequiredOutsideDevelopment(t *testing.T) {
	setValid(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.RequireGitHubWebhook(); err == nil || !strings.Contains(err.Error(), "GITHUB_WEBHOOK_SECRET") {
		t.Errorf("got %v", err)
	}
	err = cfg.RequireGitHubApp()
	if err == nil || !strings.Contains(err.Error(), "GITHUB_APP_ID") || !strings.Contains(err.Error(), "GITHUB_PRIVATE_KEY") {
		t.Errorf("got %v", err)
	}

	cfg.AppEnv = EnvDevelopment
	if cfg.RequireGitHubWebhook() != nil || cfg.RequireGitHubApp() != nil {
		t.Error("GitHub settings must be optional in development")
	}
}

func TestLLMDefaults(t *testing.T) {
	setValid(t)
	t.Setenv("LLM_PROVIDER", "anthropic")
	t.Setenv("LLM_MODEL", "claude-sonnet-5-5")
	t.Setenv("LLM_MONTHLY_BUDGET_USD", "12.5")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Model != "claude-sonnet-5-5" || cfg.LLM.VerifyModel != "claude-sonnet-5-5" || cfg.LLM.Effort != "high" ||
		cfg.LLM.MonthlyBudgetMicroUSD != 12_500_000 || cfg.LLM.MaxDiffTokens != 200_000 {
		t.Errorf("unexpected LLM config %+v", cfg.LLM)
	}
	if err := cfg.RequireLLM(); err == nil {
		t.Error("an API key must be required outside development")
	}
}

func TestGeminiLLMConfiguration(t *testing.T) {
	setValid(t)
	t.Setenv("GEMINI_API_KEY", "gemini-test-key")
	t.Setenv("GEMINI_MODEL", "gemini-3.8-flash")
	t.Setenv("LLM_EFFORT", "medium")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Provider != "gemini" || cfg.LLM.APIKey != "gemini-test-key" ||
		cfg.LLM.Model != "gemini-3.8-flash" || cfg.LLM.VerifyModel != "gemini-3.8-flash" ||
		cfg.LLM.Effort != "medium" || cfg.LLM.GeminiRequestsPerMinute != 3 ||
		cfg.LLM.GeminiRequestsPerDay != 20 || cfg.LLM.GeminiMaxRetries != 2 {
		t.Errorf("unexpected Gemini config %+v", cfg.LLM)
	}
	if err := cfg.RequireLLM(); err != nil {
		t.Error(err)
	}

	t.Setenv("GEMINI_API_KEY", "")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.RequireLLM(); err == nil || !strings.Contains(err.Error(), "GEMINI_API_KEY") {
		t.Errorf("got %v, want the Gemini key requirement", err)
	}
}

func TestGroqLLMConfiguration(t *testing.T) {
	setValid(t)
	t.Setenv("LLM_PROVIDER", "groq")
	t.Setenv("GROQ_API_KEY", "groq-test-key")
	t.Setenv("GROQ_MODEL", "openai/gpt-oss-120b")
	t.Setenv("LLM_EFFORT", "high")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Provider != "groq" || cfg.LLM.APIKey != "groq-test-key" ||
		cfg.LLM.Model != "openai/gpt-oss-120b" || cfg.LLM.VerifyModel != cfg.LLM.Model ||
		cfg.LLM.GroqRequestTokenBudget != defaultGroqRequestTokenBudget ||
		cfg.LLM.GroqTPMBudget != defaultGroqTPMBudget {
		t.Errorf("unexpected Groq config %+v", cfg.LLM)
	}
	if err := cfg.RequireLLM(); err != nil {
		t.Error(err)
	}

	t.Setenv("GROQ_BASE_URL", "nope")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "GROQ_BASE_URL") {
		t.Errorf("got %v, want an invalid Groq base URL error", err)
	}
	t.Setenv("GROQ_BASE_URL", "")
	t.Setenv("LLM_EFFORT", "max")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "when LLM_PROVIDER is groq") {
		t.Errorf("got %v, want an invalid Groq effort error", err)
	}
	t.Setenv("LLM_EFFORT", "high")

	t.Setenv("GROQ_REQUEST_TOKEN_BUDGET", "8000")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "GROQ_REQUEST_TOKEN_BUDGET") {
		t.Errorf("got %v, want an invalid Groq request budget error", err)
	}
	t.Setenv("GROQ_REQUEST_TOKEN_BUDGET", "")
	t.Setenv("GROQ_TPM_BUDGET", "8000")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "GROQ_TPM_BUDGET") {
		t.Errorf("got %v, want an invalid Groq TPM budget error", err)
	}
	t.Setenv("GROQ_TPM_BUDGET", "")

	t.Setenv("GROQ_API_KEY", "")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.RequireLLM(); err == nil || !strings.Contains(err.Error(), "GROQ_API_KEY") {
		t.Errorf("got %v, want the Groq key requirement", err)
	}
}

func TestLLMProviderDefaultsToGemini(t *testing.T) {
	setValid(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Provider != "gemini" || cfg.LLM.Model != defaultGeminiModel || cfg.LLM.VerifyModel != defaultGeminiModel {
		t.Errorf("unexpected default provider configuration %+v", cfg.LLM)
	}
}

func TestDashboardConfig(t *testing.T) {
	setValid(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	err = cfg.RequireDashboard()
	if err == nil || !strings.Contains(err.Error(), "GITHUB_CLIENT_ID") || !strings.Contains(err.Error(), "SESSION_KEY") {
		t.Errorf("got %v, want the missing settings listed", err)
	}

	t.Setenv("GITHUB_CLIENT_ID", "Iv1.abc")
	t.Setenv("GITHUB_CLIENT_SECRET", "secret")
	t.Setenv("PUBLIC_URL", "https://api.example.com/")
	t.Setenv("DASHBOARD_ORIGIN", "https://app.example.com")
	t.Setenv("SESSION_KEY", "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.RequireDashboard(); err != nil {
		t.Error(err)
	}
	if cfg.Dashboard.PublicURL != "https://api.example.com" || cfg.Dashboard.WebURL != "https://github.com" || len(cfg.Dashboard.SessionKey) != 32 {
		t.Errorf("unexpected dashboard config %+v", cfg.Dashboard)
	}

	// A bad key is reported without echoing it.
	t.Setenv("SESSION_KEY", "not-base64-secret!!")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), "not-base64-secret") {
		t.Errorf("got %v", err)
	}
}
