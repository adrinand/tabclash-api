package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func envMap(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL": "postgres://user:pass@localhost:5432/tabclash",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.DatabaseURL != "postgres://user:pass@localhost:5432/tabclash" {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	if cfg.Port != DefaultPort {
		t.Errorf("Port = %d, want %d", cfg.Port, DefaultPort)
	}
	if cfg.Env != DefaultEnv {
		t.Errorf("Env = %q, want %q", cfg.Env, DefaultEnv)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want info", cfg.LogLevel)
	}
	if cfg.RequestTimeout != DefaultRequestTimeout {
		t.Errorf("RequestTimeout = %v, want %v", cfg.RequestTimeout, DefaultRequestTimeout)
	}
	if cfg.ShutdownTimeout != DefaultShutdownTimeout {
		t.Errorf("ShutdownTimeout = %v, want %v", cfg.ShutdownTimeout, DefaultShutdownTimeout)
	}
	if cfg.SessionTTL != DefaultSessionTTL {
		t.Errorf("SessionTTL = %v, want %v", cfg.SessionTTL, DefaultSessionTTL)
	}
	if cfg.SessionRefreshInterval != DefaultSessionRefreshInterval {
		t.Errorf("SessionRefreshInterval = %v, want %v", cfg.SessionRefreshInterval, DefaultSessionRefreshInterval)
	}
	if cfg.Addr() != ":8080" {
		t.Errorf("Addr() = %q, want :8080", cfg.Addr())
	}
	if cfg.GoogleOIDC.IssuerURL != "https://accounts.google.com" {
		t.Errorf("GoogleOIDC.IssuerURL = %q, want Google issuer", cfg.GoogleOIDC.IssuerURL)
	}
	if cfg.GoogleOIDC.Enabled() {
		t.Error("GoogleOIDC.Enabled() = true with no credentials")
	}
	if cfg.SlackOIDC.IssuerURL != "https://slack.com" {
		t.Errorf("SlackOIDC.IssuerURL = %q, want Slack issuer", cfg.SlackOIDC.IssuerURL)
	}
	if cfg.SlackOIDC.Enabled() {
		t.Error("SlackOIDC.Enabled() = true with no credentials")
	}
}

func TestLoadOverrides(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":             "postgres://localhost/tabclash",
		"PORT":                     "9090",
		"ENV":                      "prod",
		"LOG_LEVEL":                "debug",
		"REQUEST_TIMEOUT":          "5s",
		"SHUTDOWN_TIMEOUT":         "20s",
		"SESSION_TTL":              "48h",
		"SESSION_REFRESH_INTERVAL": "30m",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Port != 9090 {
		t.Errorf("Port = %d, want 9090", cfg.Port)
	}
	if cfg.Env != "prod" {
		t.Errorf("Env = %q, want prod", cfg.Env)
	}
	if cfg.LogLevel != slog.LevelDebug {
		t.Errorf("LogLevel = %v, want debug", cfg.LogLevel)
	}
	if cfg.RequestTimeout != 5*time.Second {
		t.Errorf("RequestTimeout = %v, want 5s", cfg.RequestTimeout)
	}
	if cfg.ShutdownTimeout != 20*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 20s", cfg.ShutdownTimeout)
	}
	if cfg.SessionTTL != 48*time.Hour {
		t.Errorf("SessionTTL = %v, want 48h", cfg.SessionTTL)
	}
	if cfg.SessionRefreshInterval != 30*time.Minute {
		t.Errorf("SessionRefreshInterval = %v, want 30m", cfg.SessionRefreshInterval)
	}
	if cfg.Addr() != ":9090" {
		t.Errorf("Addr() = %q, want :9090", cfg.Addr())
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"PORT":                     "abc",
		"ENV":                      "staging",
		"LOG_LEVEL":                "verbose",
		"REQUEST_TIMEOUT":          "soon",
		"SHUTDOWN_TIMEOUT":         "-1s",
		"SESSION_TTL":              "nope",
		"SESSION_REFRESH_INTERVAL": "0s",
	}))
	if err == nil {
		t.Fatal("Load() error = nil, want invalid configuration error")
	}

	message := err.Error()
	for _, fragment := range []string{
		"DATABASE_URL is required",
		"PORT must be an integer",
		"ENV must be one of",
		"LOG_LEVEL must be one of",
		"REQUEST_TIMEOUT must be a duration",
		"SHUTDOWN_TIMEOUT must be positive",
		"SESSION_TTL must be a duration",
		"SESSION_REFRESH_INTERVAL must be positive",
	} {
		if !strings.Contains(message, fragment) {
			t.Errorf("error %q does not contain %q", message, fragment)
		}
	}
}

func TestLoadRejectsPortOutOfRange(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL": "postgres://localhost/tabclash",
		"PORT":         "70000",
	}))
	if err == nil || !strings.Contains(err.Error(), "PORT must be between 1 and 65535") {
		t.Fatalf("Load() error = %v, want port range error", err)
	}
}

func TestLoadGoogleOIDCConfig(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":         "postgres://localhost/tabclash",
		"GOOGLE_ISSUER_URL":    "https://issuer.example.com",
		"GOOGLE_CLIENT_ID":     "google-client",
		"GOOGLE_CLIENT_SECRET": "google-secret",
		"GOOGLE_REDIRECT_URL":  "http://localhost:5173/auth/callback/google",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.GoogleOIDC.Enabled() {
		t.Fatal("GoogleOIDC.Enabled() = false, want true")
	}
	if cfg.GoogleOIDC.IssuerURL != "https://issuer.example.com" ||
		cfg.GoogleOIDC.ClientID != "google-client" ||
		cfg.GoogleOIDC.ClientSecret != "google-secret" ||
		cfg.GoogleOIDC.RedirectURL != "http://localhost:5173/auth/callback/google" {
		t.Errorf("GoogleOIDC = %+v", cfg.GoogleOIDC)
	}
}

func TestLoadGoogleOIDCDefaultsRedirect(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":         "postgres://localhost/tabclash",
		"GOOGLE_CLIENT_ID":     "google-client",
		"GOOGLE_CLIENT_SECRET": "google-secret",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.GoogleOIDC.RedirectURL != DefaultGoogleRedirectURL {
		t.Errorf("GoogleOIDC.RedirectURL = %q, want %q", cfg.GoogleOIDC.RedirectURL, DefaultGoogleRedirectURL)
	}
}

func TestLoadSlackOIDCConfig(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":        "postgres://localhost/tabclash",
		"SLACK_ISSUER_URL":    "https://slack-issuer.example.com",
		"SLACK_CLIENT_ID":     "slack-client",
		"SLACK_CLIENT_SECRET": "slack-secret",
		"SLACK_REDIRECT_URL":  "http://localhost:5173/auth/callback/slack",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.SlackOIDC.Enabled() {
		t.Fatal("SlackOIDC.Enabled() = false, want true")
	}
	if cfg.SlackOIDC.IssuerURL != "https://slack-issuer.example.com" ||
		cfg.SlackOIDC.ClientID != "slack-client" ||
		cfg.SlackOIDC.ClientSecret != "slack-secret" ||
		cfg.SlackOIDC.RedirectURL != "http://localhost:5173/auth/callback/slack" {
		t.Errorf("SlackOIDC = %+v", cfg.SlackOIDC)
	}
}

func TestLoadSlackOIDCDefaults(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":        "postgres://localhost/tabclash",
		"SLACK_CLIENT_ID":     "slack-client",
		"SLACK_CLIENT_SECRET": "slack-secret",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.SlackOIDC.IssuerURL != "https://slack.com" || cfg.SlackOIDC.RedirectURL != DefaultSlackRedirectURL {
		t.Errorf("SlackOIDC defaults = %+v", cfg.SlackOIDC)
	}
}

func TestLoadRejectsHTTPOIDCInProduction(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		fragment string
	}{
		{
			name: "google",
			env: map[string]string{
				"GOOGLE_CLIENT_ID":     "google-client",
				"GOOGLE_CLIENT_SECRET": "google-secret",
				"GOOGLE_REDIRECT_URL":  "http://localhost:5173/auth/callback/google",
			},
			fragment: "GOOGLE_REDIRECT_URL must use https in production",
		},
		{
			name: "slack",
			env: map[string]string{
				"SLACK_CLIENT_ID":     "slack-client",
				"SLACK_CLIENT_SECRET": "slack-secret",
				"SLACK_REDIRECT_URL":  "http://localhost:5173/auth/callback/slack",
			},
			fragment: "SLACK_REDIRECT_URL must use https in production",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := map[string]string{
				"DATABASE_URL": "postgres://localhost/tabclash",
				"ENV":          "prod",
			}
			for key, value := range tt.env {
				values[key] = value
			}
			_, err := Load(envMap(values))
			if err == nil || !strings.Contains(err.Error(), tt.fragment) {
				t.Fatalf("Load() error = %v, want %q", err, tt.fragment)
			}
		})
	}
}

func TestLoadRejectsIncompleteSlackOIDCConfig(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":        "postgres://localhost/tabclash",
		"SLACK_CLIENT_SECRET": "slack-secret",
		"SLACK_REDIRECT_URL":  "not a url",
	}))
	if err == nil {
		t.Fatal("Load() error = nil, want Slack OIDC configuration error")
	}
	message := err.Error()
	for _, fragment := range []string{
		"SLACK_REDIRECT_URL must be an absolute http(s) URL",
		"SLACK_CLIENT_ID is required when OIDC is configured",
	} {
		if !strings.Contains(message, fragment) {
			t.Errorf("error %q does not contain %q", message, fragment)
		}
	}
}

func TestLoadRejectsIncompleteGoogleOIDCConfig(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":        "postgres://localhost/tabclash",
		"GOOGLE_CLIENT_ID":    "google-client",
		"GOOGLE_REDIRECT_URL": "not a url",
	}))
	if err == nil {
		t.Fatal("Load() error = nil, want OIDC configuration error")
	}
	message := err.Error()
	for _, fragment := range []string{
		"GOOGLE_REDIRECT_URL must be an absolute http(s) URL",
		"GOOGLE_CLIENT_SECRET is required when OIDC is configured",
	} {
		if !strings.Contains(message, fragment) {
			t.Errorf("error %q does not contain %q", message, fragment)
		}
	}
}

func TestLoadRejectsRefreshIntervalNotLessThanTTL(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":             "postgres://localhost/tabclash",
		"SESSION_TTL":              "30m",
		"SESSION_REFRESH_INTERVAL": "1h",
	}))
	if err == nil || !strings.Contains(err.Error(), "SESSION_REFRESH_INTERVAL must be less than SESSION_TTL") {
		t.Fatalf("Load() error = %v, want refresh/TTL error", err)
	}
}
