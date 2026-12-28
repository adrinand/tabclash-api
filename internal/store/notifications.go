package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// insertMatchNotifications writes one in-app notification per recipient in the
// caller's transaction. The match transition is the idempotency boundary: this
// helper only runs when the transition actually changes state.
func insertMatchNotifications(ctx context.Context, db DBTX, matchID uuid.UUID, notificationType string, recipients []uuid.UUID, now time.Time) error {
	if len(recipients) == 0 {
		return nil
	}
	data, err := json.Marshal(map[string]string{"match_id": matchID.String()})
	if err != nil {
		return err
	}
	seen := make(map[uuid.UUID]struct{}, len(recipients))
	for _, userID := range recipients {
		if userID == uuid.Nil {
			continue
		}
		if _, exists := seen[userID]; exists {
			continue
		}
		seen[userID] = struct{}{}
		notificationID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO notifications (
				id, user_id, match_id, type, channel, status, data, created_at
			)
			VALUES ($1, $2, $3, $4, 'in_app', 'sent', $5::jsonb, $6)
		`, notificationID, userID, matchID, notificationType, string(data), now.UTC()); err != nil {
			return err
		}
	}
	return nil
}
