package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultPort                   = 8080
	DefaultEnv                    = "dev"
	DefaultLogLevel               = "info"
	DefaultRequestTimeout         = 10 * time.Second
	DefaultShutdownTimeout        = 10 * time.Second
	DefaultSessionTTL             = 720 * time.Hour
	DefaultSessionRefreshInterval = time.Hour
)

// Config holds the API configuration loaded from environment variables.
type Config struct {
	DatabaseURL            string
	Port                   int
	Env                    string
	LogLevel               slog.Level
	RequestTimeout         time.Duration
	ShutdownTimeout        time.Duration
	SessionTTL             time.Duration
	SessionRefreshInterval time.Duration
}

// LoadFromEnv loads configuration from the process environment.
func LoadFromEnv() (Config, error) {
	return Load(os.Getenv)
}

type lookupFunc = func(string) string

// Load parses configuration using the provided environment lookup function
// and reports every invalid value at once.
func Load(getenv lookupFunc) (Config, error) {
	cfg := Config{
		DatabaseURL:            strings.TrimSpace(getenv("DATABASE_URL")),
		Port:                   DefaultPort,
		Env:                    DefaultEnv,
		LogLevel:               slog.LevelInfo,
		RequestTimeout:         DefaultRequestTimeout,
		ShutdownTimeout:        DefaultShutdownTimeout,
		SessionTTL:             DefaultSessionTTL,
		SessionRefreshInterval: DefaultSessionRefreshInterval,
	}

	var problems []string

	if cfg.DatabaseURL == "" {
		problems = append(problems, "DATABASE_URL is required")
	}

	if raw := strings.TrimSpace(getenv("PORT")); raw != "" {
		port, err := strconv.Atoi(raw)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("PORT must be an integer, got %q", raw))
		case port < 1 || port > 65535:
			problems = append(problems, fmt.Sprintf("PORT must be between 1 and 65535, got %d", port))
		default:
			cfg.Port = port
		}
	}

	if raw := strings.TrimSpace(getenv("ENV")); raw != "" {
		switch raw {
		case "dev", "prod", "test":
			cfg.Env = raw
		default:
			problems = append(problems, fmt.Sprintf("ENV must be one of dev, prod, test, got %q", raw))
		}
	}

	if raw := strings.TrimSpace(getenv("LOG_LEVEL")); raw != "" {
		level, err := parseLogLevel(raw)
		if err != nil {
			problems = append(problems, err.Error())
		} else {
			cfg.LogLevel = level
		}
	}

	parseDuration := func(name string, fallback time.Duration) time.Duration {
		raw := strings.TrimSpace(getenv(name))
		if raw == "" {
			return fallback
		}
		value, err := time.ParseDuration(raw)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s must be a duration, got %q", name, raw))
			return fallback
		}
		if value <= 0 {
			problems = append(problems, fmt.Sprintf("%s must be positive, got %q", name, raw))
			return fallback
		}
		return value
	}

	cfg.RequestTimeout = parseDuration("REQUEST_TIMEOUT", DefaultRequestTimeout)
	cfg.ShutdownTimeout = parseDuration("SHUTDOWN_TIMEOUT", DefaultShutdownTimeout)
	cfg.SessionTTL = parseDuration("SESSION_TTL", DefaultSessionTTL)
	cfg.SessionRefreshInterval = parseDuration("SESSION_REFRESH_INTERVAL", DefaultSessionRefreshInterval)

	if cfg.SessionRefreshInterval >= cfg.SessionTTL {
		problems = append(problems, "SESSION_REFRESH_INTERVAL must be less than SESSION_TTL")
	}

	if len(problems) > 0 {
		return Config{}, errors.New("invalid configuration: " + strings.Join(problems, "; "))
	}

	return cfg, nil
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(raw) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return slog.LevelInfo, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error, got %q", raw)
	}
}

// Addr returns the listen address for the HTTP server.
func (c Config) Addr() string {
	return fmt.Sprintf(":%d", c.Port)
}
