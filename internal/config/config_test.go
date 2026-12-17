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
