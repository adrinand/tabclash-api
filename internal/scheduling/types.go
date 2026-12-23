// Package scheduling provides the in-process poller that executes persisted
// Postgres jobs.
package scheduling

import (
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

// Config controls the poller loop and retry behavior.
type Config struct {
	PollInterval time.Duration
	LockTimeout  time.Duration
	MaxAttempts  int
	RetryBackoff time.Duration
	WorkerID     string
}
