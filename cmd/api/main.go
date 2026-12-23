package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/adrinand/tabclash-api/internal/config"
	"github.com/adrinand/tabclash-api/internal/db"
	"github.com/adrinand/tabclash-api/internal/realtime"
	schedulingservice "github.com/adrinand/tabclash-api/internal/scheduling"
	"github.com/adrinand/tabclash-api/internal/server"
	authservice "github.com/adrinand/tabclash-api/internal/service/auth"
	engagementservice "github.com/adrinand/tabclash-api/internal/service/engagement"
	groupsservice "github.com/adrinand/tabclash-api/internal/service/groups"
	matchesservice "github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	ratingsservice "github.com/adrinand/tabclash-api/internal/service/ratings"
	"github.com/adrinand/tabclash-api/internal/store"
)

func main() {
	os.Exit(run())
}

func run() int {
	bootstrap := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.LoadFromEnv()
	if err != nil {
		bootstrap.Error("invalid configuration", "error", err)
		return 1
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	startupCtx, cancelStartup := context.WithTimeout(ctx, cfg.RequestTimeout)
	pool, err := db.OpenConnection(startupCtx, cfg.DatabaseURL)
	if err != nil {
		cancelStartup()
		logger.Error("database connection failed", "error", err)
		return 1
	}
	defer pool.Close()

	providers := map[string]authservice.OIDCProviderClient{}
	if cfg.GoogleOIDC.Enabled() {
		provider, err := authservice.NewOIDCProvider(startupCtx, authservice.GoogleOIDCProviderConfig(
			cfg.GoogleOIDC.IssuerURL,
			cfg.GoogleOIDC.ClientID,
			cfg.GoogleOIDC.ClientSecret,
			cfg.GoogleOIDC.RedirectURL,
		))
		if err != nil {
			cancelStartup()
			logger.Error("OIDC provider setup failed", "provider", "google", "error", err)
			return 1
		}
		providers["google"] = provider
	}
	if cfg.SlackOIDC.Enabled() {
		provider, err := authservice.NewOIDCProvider(startupCtx, authservice.SlackOIDCProviderConfig(
			cfg.SlackOIDC.IssuerURL,
			cfg.SlackOIDC.ClientID,
			cfg.SlackOIDC.ClientSecret,
			cfg.SlackOIDC.RedirectURL,
		))
		if err != nil {
			cancelStartup()
			logger.Error("OIDC provider setup failed", "provider", "slack", "error", err)
			return 1
		}
		providers["slack"] = provider
	}
	cancelStartup()

	accountsStore := store.NewAccountsStore(pool)
	ratingsStore := store.NewRatingsStore(pool)
	groupsStore := store.NewGroupsStore(pool)
	matchesStore := store.NewMatchesStore(pool)
	jobsStore := store.NewJobsStore(pool)
	engagementStore := store.NewEngagementStore(pool)
	policyService := policy.NewPolicyService()
	broker, err := realtime.NewValkeyBroker(ctx, realtime.Config{
		URL:                cfg.ValkeyURL,
		MaxStreamsPerMatch: cfg.MaxMatchStreams,
		MaxStreamsPerUser:  cfg.MaxUserStreams,
		Logger:             logger,
	})
	if err != nil {
		logger.Error("valkey broker setup failed", "error", err)
		return 1
	}
	authService := authservice.NewService(accountsStore, policyService, cfg.SessionTTL, cfg.SessionRefreshInterval, broker)
	oidcService := authservice.NewOIDCService(accountsStore, authService, providers, authservice.NewMemoryOIDCStateStore())
	groupsService := groupsservice.NewService(groupsStore, policyService, broker)
	ratingsService := ratingsservice.NewService(ratingsStore)
	engagementService := engagementservice.NewService(engagementStore)
	matchesService := matchesservice.NewService(
		matchesStore,
		policyService,
		groupsservice.NewRules(),
		broker,
		authService,
		matchesservice.Timings{
			ReminderAfter:     cfg.MatchReminderAfter,
			ExpiryAfter:       cfg.MatchExpiryAfter,
			AutoValidateAfter: cfg.ResultAutoValidateAfter,
		},
		engagementService,
	)
	jobRunner := schedulingservice.NewRunner(
		jobsStore,
		ratingsService,
		engagementService,
		matchesService,
		schedulingservice.Config{
			PollInterval: cfg.JobPollInterval,
			LockTimeout:  cfg.JobLockTimeout,
			MaxAttempts:  cfg.JobMaxAttempts,
			RetryBackoff: cfg.JobRetryBackoff,
		},
		logger,
	)
	go jobRunner.Run(ctx)
	srv := server.New(cfg, logger, authService, oidcService, groupsService, matchesService,
		ratingsService, engagementService)
	httpServer := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.RequestTimeout,
		WriteTimeout:      cfg.RequestTimeout + 5*time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", cfg.Addr(), "env", cfg.Env)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		logger.Error("http server failed", "error", err)
		return 1
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	matchesService.Shutdown()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancelShutdown()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
		_ = httpServer.Close()
		return 1
	}
	logger.Info("server stopped")
	return 0
}
