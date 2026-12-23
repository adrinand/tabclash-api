package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adrinand/tabclash-api/internal/scheduling"
)

// JobsStore persists and claims background jobs using Postgres row locks.
type JobsStore struct {
	db DBTX
	tx *TxRunner
}

// NewJobsStore constructs a JobsStore over pool.
func NewJobsStore(pool *pgxpool.Pool) *JobsStore {
	return &JobsStore{db: pool, tx: NewTxRunner(pool)}
}

func enqueueJob(ctx context.Context, db DBTX, kind, dedupeKey string, payload any, runAt time.Time) error {
	jobID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	var raw []byte
	switch value := payload.(type) {
	case nil:
		raw = []byte("{}")
	case json.RawMessage:
		raw = value
	default:
		raw, err = json.Marshal(value)
		if err != nil {
			return err
		}
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var key any
	if dedupeKey != "" {
		key = dedupeKey
	}
	_, err = db.Exec(ctx, `
		INSERT INTO jobs (id, kind, dedupe_key, payload, run_at)
		VALUES ($1, $2, $3, $4::jsonb, $5)
		ON CONFLICT DO NOTHING
	`, jobID, kind, key, string(raw), runAt.UTC())
	return err
}

// RequeueStale makes jobs whose worker lock timed out claimable again, failing
// jobs that already exhausted their attempts.
func (s *JobsStore) RequeueStale(ctx context.Context, now time.Time, lockTimeout time.Duration, maxAttempts int) error {
	cutoff := now.UTC().Add(-lockTimeout)
	if _, err := s.db.Exec(ctx, `
		UPDATE jobs
		SET status = 'failed', completed_at = $2, updated_at = $2,
			locked_at = NULL, locked_by = NULL,
			last_error = COALESCE(last_error, 'worker lock timed out after max attempts')
		WHERE status = 'running' AND locked_at < $1
			AND attempts >= LEAST(max_attempts, $3)
	`, cutoff, now.UTC(), maxAttempts); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `
		UPDATE jobs
		SET status = 'queued', locked_at = NULL, locked_by = NULL,
			run_at = $2, updated_at = $2
		WHERE status = 'running' AND locked_at < $1
	`, cutoff, now.UTC())
	return err
}

// ClaimJob locks and returns the next due queued job, or ok=false when none is
// available.
func (s *JobsStore) ClaimJob(ctx context.Context, workerID string, now time.Time) (scheduling.Job, bool, error) {
	var job scheduling.Job
	claimed := false
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var payload string
		var runAt time.Time
		err := db.QueryRow(ctx, `
			SELECT id, kind, payload::text, attempts, max_attempts, run_at
			FROM jobs
			WHERE status = 'queued' AND run_at <= $1
			ORDER BY run_at, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		`, now.UTC()).Scan(&job.ID, &job.Kind, &payload, &job.Attempts, &job.MaxAttempts, &runAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		tag, err := db.Exec(ctx, `
			UPDATE jobs
			SET status = 'running', attempts = attempts + 1,
				locked_at = $2, locked_by = $3, updated_at = $2
			WHERE id = $1 AND status = 'queued'
		`, job.ID, now.UTC(), workerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		job.Attempts++
		job.RunAt = runAt.UTC()
		if payload == "" {
			payload = "{}"
		}
		job.Payload = json.RawMessage(payload)
		claimed = true
		return nil
	})
	if err != nil {
		return scheduling.Job{}, false, err
	}
	return job, claimed, nil
}

// CompleteJob marks a claimed job succeeded.
func (s *JobsStore) CompleteJob(ctx context.Context, jobID uuid.UUID, now time.Time) error {
	_, err := s.db.Exec(ctx, `
		UPDATE jobs
		SET status = 'succeeded', completed_at = $2, updated_at = $2,
			locked_at = NULL, locked_by = NULL, last_error = NULL
		WHERE id = $1
	`, jobID, now.UTC())
	return err
}

// FailJob either requeues a failed job at retryAt or marks it permanently
// failed when retryAt is nil.
func (s *JobsStore) FailJob(ctx context.Context, jobID uuid.UUID, now time.Time, retryAt *time.Time, message string) error {
	if len(message) > 2000 {
		message = message[:2000]
	}
	if retryAt == nil {
		_, err := s.db.Exec(ctx, `
			UPDATE jobs
			SET status = 'failed', completed_at = $2, updated_at = $2,
				locked_at = NULL, locked_by = NULL, last_error = $3
			WHERE id = $1
		`, jobID, now.UTC(), message)
		return err
	}
	_, err := s.db.Exec(ctx, `
		UPDATE jobs
		SET status = 'queued', run_at = $2, updated_at = $3,
			locked_at = NULL, locked_by = NULL, last_error = $4
		WHERE id = $1
	`, jobID, retryAt.UTC(), now.UTC(), message)
	return err
}

// nullableUUID converts a nullable UUID field into an any suitable for SQL.
func nullableUUID(value *uuid.UUID) any {
	if value == nil {
		return nil
	}
	return *value
}
