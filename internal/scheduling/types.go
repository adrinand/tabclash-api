// Package scheduling provides the in-process poller that executes persisted
// Postgres jobs.
package scheduling

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Job is a claimed persisted background job.
type Job struct {
	ID          uuid.UUID
	Kind        string
	Payload     json.RawMessage
	Attempts    int
	MaxAttempts int
	RunAt       time.Time
}

// Store is the persistence surface for the job queue.
type Store interface {
	RequeueStale(ctx context.Context, now time.Time, lockTimeout time.Duration, maxAttempts int) error
	ClaimJob(ctx context.Context, workerID string, now time.Time) (Job, bool, error)
	CompleteJob(ctx context.Context, jobID uuid.UUID, now time.Time) error
	FailJob(ctx context.Context, jobID uuid.UUID, now time.Time, retryAt *time.Time, message string) error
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

// Config controls the poller loop and retry behavior.
type Config struct {
	PollInterval time.Duration
	LockTimeout  time.Duration
	MaxAttempts  int
	RetryBackoff time.Duration
	WorkerID     string
}
