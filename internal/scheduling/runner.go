package scheduling

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

// ErrJobLeaseLost is returned when a worker tries to finish a job it no longer
// owns.
var ErrJobLeaseLost = errors.New("job lease lost")

// Store is the persistence surface for the job queue.
type Store interface {
	RequeueStale(ctx context.Context, now time.Time, lockTimeout time.Duration, maxAttempts int) error
	ClaimJob(ctx context.Context, workerID string, now time.Time) (Job, bool, error)
	CompleteJob(ctx context.Context, jobID uuid.UUID, workerID string, now time.Time) error
	FailJob(ctx context.Context, jobID uuid.UUID, workerID string, now time.Time, retryAt *time.Time, message string) error
}

// RatingApplier applies agreed match results to group rating snapshots.
type RatingApplier interface {
	Apply(ctx context.Context, matchID uuid.UUID) error
}

// Engagement handles engagement reward jobs.
type Engagement interface {
	ProcessMatchValid(ctx context.Context, matchID uuid.UUID) error
	ProcessConfirmation(ctx context.Context, matchID, userID uuid.UUID) error
	Backfill(ctx context.Context) error
}

// MatchLifecycle handles reminder, expiry and auto-validation transitions.
type MatchLifecycle interface {
	RemindOpenMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error
	ExpireMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error
	AutoValidateMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error
}

// Runner polls, claims and executes persisted jobs.
type Runner struct {
	store      Store
	ratings    RatingApplier
	engagement Engagement
	lifecycle  MatchLifecycle
	cfg        Config
	logger     *slog.Logger
	now        func() time.Time
}

// NewRunner constructs a Runner.
func NewRunner(store Store, ratings RatingApplier, engagement Engagement, lifecycle MatchLifecycle, cfg Config, logger *slog.Logger) *Runner {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 5 * time.Second
	}
	if cfg.LockTimeout <= 0 {
		cfg.LockTimeout = 5 * time.Minute
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 10
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = 30 * time.Second
	}
	if cfg.WorkerID == "" {
		cfg.WorkerID = uuid.NewString()
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		store:      store,
		ratings:    ratings,
		engagement: engagement,
		lifecycle:  lifecycle,
		cfg:        cfg,
		logger:     logger,
		now:        time.Now,
	}
}

// Run polls and processes jobs until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.PollInterval)
	defer ticker.Stop()
	for {
		r.drain(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r *Runner) drain(ctx context.Context) {
	now := r.now().UTC()
	if err := r.store.RequeueStale(ctx, now, r.cfg.LockTimeout, r.cfg.MaxAttempts); err != nil {
		r.logger.ErrorContext(ctx, "requeue stale jobs failed", "error", err)
	}
	for {
		if ctx.Err() != nil {
			return
		}
		processed, err := r.ProcessNext(ctx)
		if err != nil {
			r.logger.ErrorContext(ctx, "job poll failed", "error", err)
			return
		}
		if !processed {
			return
		}
	}
}

// ProcessNext claims and processes at most one job, reporting whether a job
// was handled.
func (r *Runner) ProcessNext(ctx context.Context) (bool, error) {
	now := r.now().UTC()
	job, ok, err := r.store.ClaimJob(ctx, r.cfg.WorkerID, now)
	if err != nil || !ok {
		return false, err
	}
	if err := r.handle(ctx, job); err != nil {
		attempts := job.Attempts
		if attempts < 1 {
			attempts = 1
		}
		if attempts >= r.cfg.MaxAttempts {
			failErr := r.store.FailJob(ctx, job.ID, r.cfg.WorkerID, now, nil, err.Error())
			if failErr != nil {
				return r.jobFailResult(ctx, job, failErr)
			}
			r.logger.ErrorContext(ctx, "job failed permanently",
				"job_id", job.ID, "kind", job.Kind, "error", err)
			return true, nil
		}
		backoff := r.cfg.RetryBackoff * time.Duration(attempts)
		retryAt := now.Add(backoff)
		failErr := r.store.FailJob(ctx, job.ID, r.cfg.WorkerID, now, &retryAt, err.Error())
		if failErr != nil {
			return r.jobFailResult(ctx, job, failErr)
		}
		r.logger.WarnContext(ctx, "job failed, retry scheduled",
			"job_id", job.ID, "kind", job.Kind, "attempt", attempts, "error", err)
		return true, nil
	}
	if err := r.store.CompleteJob(ctx, job.ID, r.cfg.WorkerID, now); err != nil {
		if errors.Is(err, ErrJobLeaseLost) {
			r.logger.WarnContext(ctx, "job lease lost while completing",
				"job_id", job.ID, "kind", job.Kind)
			return true, nil
		}
		return true, err
	}
	return true, nil
}

func (r *Runner) jobFailResult(ctx context.Context, job Job, err error) (bool, error) {
	if errors.Is(err, ErrJobLeaseLost) {
		r.logger.WarnContext(ctx, "job lease lost while failing",
			"job_id", job.ID, "kind", job.Kind)
		return true, nil
	}
	return true, err
}

type matchPayload struct {
	MatchID string `json:"match_id"`
	UserID  string `json:"user_id"`
}

func (r *Runner) handle(ctx context.Context, job Job) error {
	now := r.now().UTC()
	var payload matchPayload
	if len(job.Payload) > 0 {
		if err := json.Unmarshal(job.Payload, &payload); err != nil && job.Kind != "achievement_backfill" {
			return fmt.Errorf("decode job payload: %w", err)
		}
	}
	matchID, err := parseUUID(payload.MatchID)
	switch job.Kind {
	case "match_reminder":
		if err != nil {
			return err
		}
		if r.lifecycle == nil {
			return errors.New("match lifecycle not configured")
		}
		return r.lifecycle.RemindOpenMatch(ctx, matchID, now)
	case "match_expiry":
		if err != nil {
			return err
		}
		if r.lifecycle == nil {
			return errors.New("match lifecycle not configured")
		}
		return r.lifecycle.ExpireMatch(ctx, matchID, now)
	case "result_auto_validate":
		if err != nil {
			return err
		}
		if r.lifecycle == nil {
			return errors.New("match lifecycle not configured")
		}
		return r.lifecycle.AutoValidateMatch(ctx, matchID, now)
	case "rating_apply":
		if err != nil {
			return err
		}
		if r.ratings == nil {
			return errors.New("rating applier not configured")
		}
		return r.ratings.Apply(ctx, matchID)
	case "engagement_match_valid":
		if err != nil {
			return err
		}
		if r.engagement == nil {
			return errors.New("engagement service not configured")
		}
		return r.engagement.ProcessMatchValid(ctx, matchID)
	case "engagement_confirmation":
		if err != nil {
			return err
		}
		userID, err := parseUUID(payload.UserID)
		if err != nil {
			return err
		}
		if r.engagement == nil {
			return errors.New("engagement service not configured")
		}
		return r.engagement.ProcessConfirmation(ctx, matchID, userID)
	case "achievement_backfill":
		if r.engagement == nil {
			return errors.New("engagement service not configured")
		}
		return r.engagement.Backfill(ctx)
	default:
		return fmt.Errorf("unknown job kind %q", job.Kind)
	}
}

func parseUUID(value string) (uuid.UUID, error) {
	if value == "" {
		return uuid.Nil, errors.New("payload is missing uuid")
	}
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, fmt.Errorf("invalid uuid %q", value)
	}
	return id, nil
}
