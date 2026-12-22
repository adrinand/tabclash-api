package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/adrinand/tabclash-api/internal/service/matches"
)

// RemindOpenMatch creates one in-app reminder notification per participant if
// the match is still open.
func (s *MatchesStore) RemindOpenMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error {
	rows, err := s.db.Query(ctx, `SELECT state FROM matches WHERE id = $1`, matchID)
	if err != nil {
		return err
	}
	if rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if state != matches.StateOpen {
			return nil
		}
	} else {
		rows.Close()
		return nil
	}

	data, err := json.Marshal(map[string]string{"match_id": matchID.String()})
	if err != nil {
		return err
	}
	return s.tx.WithTx(ctx, func(db DBTX) error {
		rows, err := db.Query(ctx, `
			SELECT user_id FROM match_participants WHERE match_id = $1 ORDER BY user_id
		`, matchID)
		if err != nil {
			return err
		}
		userIDs := make([]uuid.UUID, 0)
		for rows.Next() {
			var userID uuid.UUID
			if err := rows.Scan(&userID); err != nil {
				rows.Close()
				return err
			}
			userIDs = append(userIDs, userID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, userID := range userIDs {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			if _, err := db.Exec(ctx, `
				INSERT INTO notifications (
					id, user_id, match_id, type, channel, status, data, created_at
				)
				SELECT $1, $2, $3, 'match_reminder', 'in_app', 'sent', $4::jsonb, $5
				WHERE NOT EXISTS (
					SELECT 1 FROM notifications n
					WHERE n.user_id = $2 AND n.match_id = $3
						AND n.type = 'match_reminder' AND n.channel = 'in_app'
				)
			`, id, userID, matchID, string(data), now.UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

// ExpireMatch marks an open match expired if it is still open.
func (s *MatchesStore) ExpireMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error {
	return s.tx.WithTx(ctx, func(db DBTX) error {
		var state string
		err := db.QueryRow(ctx, `SELECT state FROM matches WHERE id = $1 FOR UPDATE`, matchID).Scan(&state)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if state != matches.StateOpen {
			return nil
		}
		if _, err := db.Exec(ctx, `
			UPDATE matches SET state = 'expired' WHERE id = $1 AND state = 'open'
		`, matchID); err != nil {
			return err
		}
		eventID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		_, err = db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, NULL, 'expired', '{}'::jsonb, $3)
		`, eventID, matchID, now.UTC())
		return err
	})
}

// AutoValidateMatch moves a pending result to valid after the 24-hour default,
// leaving confirmed_by nil so verifier credit is never fabricated, and enqueues
// rating recomputation for rated matches plus the engagement job.
func (s *MatchesStore) AutoValidateMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error {
	return s.tx.WithTx(ctx, func(db DBTX) error {
		var (
			state    string
			friendly bool
			groupID  uuid.UUID
			sport    string
			format   string
		)
		err := db.QueryRow(ctx, `
			SELECT state, friendly, group_id, sport, format
			FROM matches WHERE id = $1 FOR UPDATE
		`, matchID).Scan(&state, &friendly, &groupID, &sport, &format)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if state != matches.StatePending {
			return nil
		}
		if _, err := db.Exec(ctx, `
			UPDATE matches
			SET state = 'valid', valid_at = $2
			WHERE id = $1 AND state = 'pending'
		`, matchID, now.UTC()); err != nil {
			return err
		}
		eventID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, NULL, 'auto_validated', '{}'::jsonb, $3)
		`, eventID, matchID, now.UTC()); err != nil {
			return err
		}
		if !friendly {
			if err := enqueueJob(ctx, db, "rating_recompute",
				"rating_recompute:auto:"+matchID.String(),
				map[string]any{
					"match_id": matchID,
					"group_id": groupID,
					"sport":    sport,
					"format":   format,
				}, now.UTC()); err != nil {
				return err
			}
		}
		return enqueueJob(ctx, db, "engagement_match_valid",
			"engagement_match_valid:"+matchID.String(),
			map[string]any{"match_id": matchID}, now.UTC())
	})
}
