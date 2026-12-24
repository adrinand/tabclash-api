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
		"VALKEY_URL":   "redis://localhost:6379/0",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.DatabaseURL != "postgres://user:pass@localhost:5432/tabclash" {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	if cfg.ValkeyURL != "redis://localhost:6379/0" {
		t.Errorf("ValkeyURL = %q", cfg.ValkeyURL)
	}
	if cfg.MaxMatchStreams != DefaultMaxMatchStreams || cfg.MaxUserStreams != DefaultMaxUserStreams {
		t.Errorf("stream caps = %d/%d, want %d/%d", cfg.MaxMatchStreams, cfg.MaxUserStreams, DefaultMaxMatchStreams, DefaultMaxUserStreams)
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
	if cfg.PublicAppURL != DefaultPublicAppURL {
		t.Errorf("PublicAppURL = %q, want %q", cfg.PublicAppURL, DefaultPublicAppURL)
	}
	if cfg.JobPollInterval != DefaultJobPollInterval || cfg.JobLockTimeout != DefaultJobLockTimeout ||
		cfg.JobMaxAttempts != DefaultJobMaxAttempts || cfg.JobRetryBackoff != DefaultJobRetryBackoff ||
		cfg.MatchReminderAfter != DefaultMatchReminderAfter || cfg.MatchExpiryAfter != DefaultMatchExpiryAfter ||
		cfg.ResultAutoValidateAfter != DefaultResultAutoValidateAfter {
		t.Errorf("job/timing defaults = %+v", cfg)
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
		"DATABASE_URL":               "postgres://localhost/tabclash",
		"PORT":                       "9090",
		"ENV":                        "prod",
		"LOG_LEVEL":                  "debug",
		"REQUEST_TIMEOUT":            "5s",
		"SHUTDOWN_TIMEOUT":           "20s",
		"SESSION_TTL":                "48h",
		"SESSION_REFRESH_INTERVAL":   "30m",
		"PUBLIC_APP_URL":             "https://app.tabclash.party/",
		"JOB_POLL_INTERVAL":          "2s",
		"JOB_LOCK_TIMEOUT":           "2m",
		"JOB_MAX_ATTEMPTS":           "5",
		"JOB_RETRY_BACKOFF":          "15s",
		"MATCH_REMINDER_AFTER":       "3h",
		"MATCH_EXPIRY_AFTER":         "48h",
		"RESULT_AUTO_VALIDATE_AFTER": "12h",
		"VALKEY_URL":                 "rediss://cache.example:6380/2",
		"SSE_MAX_STREAMS_PER_MATCH":  "20",
		"SSE_MAX_STREAMS_PER_USER":   "4",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ValkeyURL != "rediss://cache.example:6380/2" {
		t.Errorf("ValkeyURL = %q, want override", cfg.ValkeyURL)
	}
	if cfg.MaxMatchStreams != 20 || cfg.MaxUserStreams != 4 {
		t.Errorf("stream caps = %d/%d, want 20/4", cfg.MaxMatchStreams, cfg.MaxUserStreams)
	}
	if cfg.PublicAppURL != "https://app.tabclash.party" {
		t.Errorf("PublicAppURL = %q, want trimmed override URL", cfg.PublicAppURL)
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
	if cfg.JobPollInterval != 2*time.Second || cfg.JobLockTimeout != 2*time.Minute ||
		cfg.JobMaxAttempts != 5 || cfg.JobRetryBackoff != 15*time.Second ||
		cfg.MatchReminderAfter != 3*time.Hour || cfg.MatchExpiryAfter != 48*time.Hour ||
		cfg.ResultAutoValidateAfter != 12*time.Hour {
		t.Errorf("job/timing overrides = %+v", cfg)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"PORT":                      "abc",
		"ENV":                       "staging",
		"LOG_LEVEL":                 "verbose",
		"REQUEST_TIMEOUT":           "soon",
		"SHUTDOWN_TIMEOUT":          "-1s",
		"SESSION_TTL":               "nope",
		"SESSION_REFRESH_INTERVAL":  "0s",
		"JOB_POLL_INTERVAL":         "nope",
		"JOB_MAX_ATTEMPTS":          "0",
		"MATCH_REMINDER_AFTER":      "-1h",
		"SSE_MAX_STREAMS_PER_MATCH": "0",
		"SSE_MAX_STREAMS_PER_USER":  "many",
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
		"JOB_POLL_INTERVAL must be a duration",
		"JOB_MAX_ATTEMPTS must be a positive integer",
		"MATCH_REMINDER_AFTER must be positive",
		"SSE_MAX_STREAMS_PER_MATCH must be a positive integer",
		"SSE_MAX_STREAMS_PER_USER must be a positive integer",
	} {
		if !strings.Contains(message, fragment) {
			t.Errorf("error %q does not contain %q", message, fragment)
		}
	}
}

func TestLoadRejectsPortOutOfRange(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL": "postgres://localhost/tabclash",
		"VALKEY_URL":   "redis://localhost:6379/0",
		"PORT":         "70000",
	}))
	if err == nil || !strings.Contains(err.Error(), "PORT must be between 1 and 65535") {
		t.Fatalf("Load() error = %v, want port range error", err)
	}
}

func TestLoadGoogleOIDCConfig(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":         "postgres://localhost/tabclash",
		"VALKEY_URL":           "redis://localhost:6379/0",
		"PUBLIC_APP_URL":       "http://localhost:5173",
		"GOOGLE_ISSUER_URL":    "https://issuer.example.com",
		"GOOGLE_CLIENT_ID":     "google-client",
		"GOOGLE_CLIENT_SECRET": "google-secret",
		"GOOGLE_REDIRECT_URL":  "https://ignored.example.com/callback",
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
		"VALKEY_URL":           "redis://localhost:6379/0",
		"GOOGLE_CLIENT_ID":     "google-client",
		"GOOGLE_CLIENT_SECRET": "google-secret",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := DefaultPublicAppURL + "/auth/callback/google"
	if cfg.GoogleOIDC.RedirectURL != want {
		t.Errorf("GoogleOIDC.RedirectURL = %q, want %q", cfg.GoogleOIDC.RedirectURL, want)
	}
}

func TestLoadSlackOIDCConfig(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":        "postgres://localhost/tabclash",
		"VALKEY_URL":          "redis://localhost:6379/0",
		"PUBLIC_APP_URL":      "http://localhost:5173",
		"SLACK_ISSUER_URL":    "https://slack-issuer.example.com",
		"SLACK_CLIENT_ID":     "slack-client",
		"SLACK_CLIENT_SECRET": "slack-secret",
		"SLACK_REDIRECT_URL":  "https://ignored.example.com/callback",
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
		"VALKEY_URL":          "redis://localhost:6379/0",
		"SLACK_CLIENT_ID":     "slack-client",
		"SLACK_CLIENT_SECRET": "slack-secret",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := DefaultPublicAppURL + "/auth/callback/slack"
	if cfg.SlackOIDC.IssuerURL != "https://slack.com" || cfg.SlackOIDC.RedirectURL != want {
		t.Errorf("SlackOIDC defaults = %+v, want redirect %q", cfg.SlackOIDC, want)
	}
}

func TestLoadOIDCRedirectsFromPublicAppURLInProduction(t *testing.T) {
	cfg, err := Load(envMap(map[string]string{
		"DATABASE_URL":         "postgres://localhost/tabclash",
		"VALKEY_URL":           "redis://localhost:6379/0",
		"ENV":                  "prod",
		"PUBLIC_APP_URL":       "https://tabclash.example.com/",
		"GOOGLE_CLIENT_ID":     "google-client",
		"GOOGLE_CLIENT_SECRET": "google-secret",
		"SLACK_CLIENT_ID":      "slack-client",
		"SLACK_CLIENT_SECRET":  "slack-secret",
	}))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.GoogleOIDC.RedirectURL != "https://tabclash.example.com/auth/callback/google" ||
		cfg.SlackOIDC.RedirectURL != "https://tabclash.example.com/auth/callback/slack" {
		t.Errorf("redirects = google %q, slack %q", cfg.GoogleOIDC.RedirectURL, cfg.SlackOIDC.RedirectURL)
	}
}

func TestLoadRejectsHTTPPublicAppURLInProduction(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":         "postgres://localhost/tabclash",
		"VALKEY_URL":           "redis://localhost:6379/0",
		"ENV":                  "prod",
		"PUBLIC_APP_URL":       "http://localhost:5173",
		"GOOGLE_CLIENT_ID":     "google-client",
		"GOOGLE_CLIENT_SECRET": "google-secret",
	}))
	if err == nil || !strings.Contains(err.Error(), "PUBLIC_APP_URL must use https in production") {
		t.Fatalf("Load() error = %v, want public app https error", err)
	}
}

func TestLoadRejectsIncompleteSlackOIDCConfig(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":        "postgres://localhost/tabclash",
		"VALKEY_URL":          "redis://localhost:6379/0",
		"SLACK_CLIENT_SECRET": "slack-secret",
	}))
	if err == nil {
		t.Fatal("Load() error = nil, want Slack OIDC configuration error")
	}
	if !strings.Contains(err.Error(), "SLACK_CLIENT_ID is required when OIDC is configured") {
		t.Errorf("error %q does not contain missing Slack client ID", err)
	}
}

func TestLoadRejectsIncompleteGoogleOIDCConfig(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":     "postgres://localhost/tabclash",
		"VALKEY_URL":       "redis://localhost:6379/0",
		"GOOGLE_CLIENT_ID": "google-client",
	}))
	if err == nil {
		t.Fatal("Load() error = nil, want OIDC configuration error")
	}
	if !strings.Contains(err.Error(), "GOOGLE_CLIENT_SECRET is required when OIDC is configured") {
		t.Errorf("error %q does not contain missing Google client secret", err)
	}
}

func TestLoadRejectsInvalidPublicAppURL(t *testing.T) {
	for _, raw := range []string{
		"not a url",
		"/relative",
		"ftp://tabclash.party",
		"https://tabclash.party?x=1",
		"https://tabclash.party#fragment",
		"https://user:pass@tabclash.party",
	} {
		_, err := Load(envMap(map[string]string{
			"DATABASE_URL":   "postgres://localhost/tabclash",
			"VALKEY_URL":     "redis://localhost:6379/0",
			"PUBLIC_APP_URL": raw,
		}))
		if err == nil || !strings.Contains(err.Error(), "PUBLIC_APP_URL must be an absolute http(s) URL") {
			t.Errorf("PUBLIC_APP_URL=%q error = %v, want absolute URL error", raw, err)
		}
	}
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":   "postgres://localhost/tabclash",
		"VALKEY_URL":     "redis://localhost:6379/0",
		"ENV":            "prod",
		"PUBLIC_APP_URL": "http://tabclash.party",
	}))
	if err == nil || !strings.Contains(err.Error(), "PUBLIC_APP_URL must use https in production") {
		t.Errorf("prod http PUBLIC_APP_URL error = %v, want https error", err)
	}
}

func TestLoadRejectsRefreshIntervalNotLessThanTTL(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL":             "postgres://localhost/tabclash",
		"VALKEY_URL":               "redis://localhost:6379/0",
		"SESSION_TTL":              "30m",
		"SESSION_REFRESH_INTERVAL": "1h",
	}))
	if err == nil || !strings.Contains(err.Error(), "SESSION_REFRESH_INTERVAL must be less than SESSION_TTL") {
		t.Fatalf("Load() error = %v, want refresh/TTL error", err)
	}
}

func TestLoadRequiresValkeyURL(t *testing.T) {
	_, err := Load(envMap(map[string]string{
		"DATABASE_URL": "postgres://localhost/tabclash",
	}))
	if err == nil || !strings.Contains(err.Error(), "VALKEY_URL is required") {
		t.Fatalf("Load() error = %v, want VALKEY_URL required error", err)
	}
}
