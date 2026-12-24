package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultPort                    = 8080
	DefaultEnv                     = "dev"
	DefaultLogLevel                = "info"
	DefaultRequestTimeout          = 10 * time.Second
	DefaultShutdownTimeout         = 10 * time.Second
	DefaultSessionTTL              = 720 * time.Hour
	DefaultSessionRefreshInterval  = time.Hour
	DefaultPublicAppURL            = "https://tabclash.party"
	DefaultJobPollInterval         = 5 * time.Second
	DefaultJobLockTimeout          = 5 * time.Minute
	DefaultJobMaxAttempts          = 10
	DefaultJobRetryBackoff         = 30 * time.Second
	DefaultMatchReminderAfter      = 6 * time.Hour
	DefaultMatchExpiryAfter        = 72 * time.Hour
	DefaultResultAutoValidateAfter = 24 * time.Hour
	DefaultMaxMatchStreams         = 64
	DefaultMaxUserStreams          = 8
)

// OIDCConfig holds one OIDC identity provider's settings.
type OIDCConfig struct {
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
}

// Enabled reports whether the provider has OIDC client credentials configured.
func (c OIDCConfig) Enabled() bool {
	return c.ClientID != "" || c.ClientSecret != ""
}

// Config holds the API configuration loaded from environment variables.
type Config struct {
	DatabaseURL             string
	ValkeyURL               string
	Port                    int
	Env                     string
	LogLevel                slog.Level
	RequestTimeout          time.Duration
	ShutdownTimeout         time.Duration
	SessionTTL              time.Duration
	SessionRefreshInterval  time.Duration
	PublicAppURL            string
	GoogleOIDC              OIDCConfig
	SlackOIDC               OIDCConfig
	JobPollInterval         time.Duration
	JobLockTimeout          time.Duration
	JobMaxAttempts          int
	JobRetryBackoff         time.Duration
	MatchReminderAfter      time.Duration
	MatchExpiryAfter        time.Duration
	ResultAutoValidateAfter time.Duration
	MaxMatchStreams         int
	MaxUserStreams          int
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
		DatabaseURL:             strings.TrimSpace(getenv("DATABASE_URL")),
		ValkeyURL:               strings.TrimSpace(getenv("VALKEY_URL")),
		Port:                    DefaultPort,
		Env:                     DefaultEnv,
		LogLevel:                slog.LevelInfo,
		RequestTimeout:          DefaultRequestTimeout,
		ShutdownTimeout:         DefaultShutdownTimeout,
		SessionTTL:              DefaultSessionTTL,
		SessionRefreshInterval:  DefaultSessionRefreshInterval,
		PublicAppURL:            DefaultPublicAppURL,
		JobPollInterval:         DefaultJobPollInterval,
		JobLockTimeout:          DefaultJobLockTimeout,
		JobMaxAttempts:          DefaultJobMaxAttempts,
		JobRetryBackoff:         DefaultJobRetryBackoff,
		MatchReminderAfter:      DefaultMatchReminderAfter,
		MatchExpiryAfter:        DefaultMatchExpiryAfter,
		ResultAutoValidateAfter: DefaultResultAutoValidateAfter,
		MaxMatchStreams:         DefaultMaxMatchStreams,
		MaxUserStreams:          DefaultMaxUserStreams,
	}

	var problems []string

	requireHTTPS := strings.TrimSpace(getenv("ENV")) == "prod"
	cfg.PublicAppURL = loadPublicAppURL(getenv, requireHTTPS, &problems)
	cfg.GoogleOIDC = loadOIDCConfig(getenv, "GOOGLE", "google", "https://accounts.google.com", cfg.PublicAppURL, requireHTTPS, &problems)
	cfg.SlackOIDC = loadOIDCConfig(getenv, "SLACK", "slack", "https://slack.com", cfg.PublicAppURL, requireHTTPS, &problems)

	if cfg.DatabaseURL == "" {
		problems = append(problems, "DATABASE_URL is required")
	}
	if cfg.ValkeyURL == "" {
		problems = append(problems, "VALKEY_URL is required")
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
	cfg.JobPollInterval = parseDuration("JOB_POLL_INTERVAL", DefaultJobPollInterval)
	cfg.JobLockTimeout = parseDuration("JOB_LOCK_TIMEOUT", DefaultJobLockTimeout)
	cfg.JobRetryBackoff = parseDuration("JOB_RETRY_BACKOFF", DefaultJobRetryBackoff)
	cfg.MatchReminderAfter = parseDuration("MATCH_REMINDER_AFTER", DefaultMatchReminderAfter)
	cfg.MatchExpiryAfter = parseDuration("MATCH_EXPIRY_AFTER", DefaultMatchExpiryAfter)
	cfg.ResultAutoValidateAfter = parseDuration("RESULT_AUTO_VALIDATE_AFTER", DefaultResultAutoValidateAfter)

	if raw := strings.TrimSpace(getenv("JOB_MAX_ATTEMPTS")); raw != "" {
		attempts, err := strconv.Atoi(raw)
		switch {
		case err != nil || attempts < 1:
			problems = append(problems, fmt.Sprintf("JOB_MAX_ATTEMPTS must be a positive integer, got %q", raw))
		default:
			cfg.JobMaxAttempts = attempts
		}
	}

	parsePositiveInt := func(name string, fallback int, dest *int) {
		raw := strings.TrimSpace(getenv(name))
		if raw == "" {
			return
		}
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			problems = append(problems, fmt.Sprintf("%s must be a positive integer, got %q", name, raw))
			return
		}
		*dest = value
	}
	parsePositiveInt("SSE_MAX_STREAMS_PER_MATCH", DefaultMaxMatchStreams, &cfg.MaxMatchStreams)
	parsePositiveInt("SSE_MAX_STREAMS_PER_USER", DefaultMaxUserStreams, &cfg.MaxUserStreams)

	if cfg.SessionRefreshInterval >= cfg.SessionTTL {
		problems = append(problems, "SESSION_REFRESH_INTERVAL must be less than SESSION_TTL")
	}

	if len(problems) > 0 {
		return Config{}, errors.New("invalid configuration: " + strings.Join(problems, "; "))
	}

	return cfg, nil
}

// loadPublicAppURL validates the public web base URL used for derived OIDC
// redirect URIs. It falls back to the default when unset.
func loadPublicAppURL(getenv lookupFunc, requireHTTPS bool, problems *[]string) string {
	raw := strings.TrimSpace(getenv("PUBLIC_APP_URL"))
	if raw == "" {
		return DefaultPublicAppURL
	}
	trimmed := strings.TrimRight(raw, "/")
	parsed, err := url.Parse(trimmed)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		*problems = append(*problems, fmt.Sprintf("PUBLIC_APP_URL must be an absolute http(s) URL with a host and no query or fragment, got %q", raw))
		return DefaultPublicAppURL
	}
	if requireHTTPS && parsed.Scheme != "https" {
		*problems = append(*problems, fmt.Sprintf("PUBLIC_APP_URL must use https in production, got %q", raw))
		return DefaultPublicAppURL
	}
	return trimmed
}

func loadOIDCConfig(getenv lookupFunc, prefix, provider, defaultIssuer, publicAppURL string, requireHTTPS bool, problems *[]string) OIDCConfig {
	issuer := strings.TrimSpace(getenv(prefix + "_ISSUER_URL"))
	if issuer == "" {
		issuer = defaultIssuer
	}
	clientID := strings.TrimSpace(getenv(prefix + "_CLIENT_ID"))
	clientSecret := strings.TrimSpace(getenv(prefix + "_CLIENT_SECRET"))
	redirectURL := publicAppURL + "/auth/callback/" + provider

	validateIssuerURL := func(name, raw string) {
		if raw == "" {
			return
		}
		parsed, err := url.Parse(raw)
		if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil ||
			(parsed.Scheme != "http" && parsed.Scheme != "https") {
			*problems = append(*problems, fmt.Sprintf("%s must be an absolute http(s) URL, got %q", name, raw))
			return
		}
		if requireHTTPS && parsed.Scheme != "https" {
			*problems = append(*problems, fmt.Sprintf("%s must use https in production, got %q", name, raw))
		}
	}
	validateIssuerURL(prefix+"_ISSUER_URL", issuer)

	cfg := OIDCConfig{
		IssuerURL:    issuer,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
	}
	if !cfg.Enabled() {
		return cfg
	}
	if clientID == "" {
		*problems = append(*problems, prefix+"_CLIENT_ID is required when OIDC is configured")
	}
	if clientSecret == "" {
		*problems = append(*problems, prefix+"_CLIENT_SECRET is required when OIDC is configured")
	}
	return cfg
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
