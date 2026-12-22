package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// enqueueJob inserts a persisted background job with optional dedupe key.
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

// nullableUUID converts a nullable UUID field into an any suitable for SQL.
func nullableUUID(value *uuid.UUID) any {
	if value == nil {
		return nil
	}
	return *value
}
