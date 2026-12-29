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
				SELECT $1, $2, $3, $4, 'in_app', 'sent', $5::jsonb, $6
				WHERE NOT EXISTS (
					SELECT 1 FROM notifications n
					WHERE n.user_id = $2 AND n.match_id = $3
						AND n.type = $4 AND n.channel = 'in_app'
				)
			`, id, userID, matchID, matches.NotificationMatchReminder, string(data), now.UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

// ExpireMatch marks an open match expired if it is still open.
func (s *MatchesStore) ExpireMatch(ctx context.Context, matchID uuid.UUID, now time.Time) (matches.MutationResult, error) {
	var result matches.MutationResult
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var state string
		var revision int64
		err := db.QueryRow(ctx, `SELECT state, revision FROM matches WHERE id = $1 FOR UPDATE`, matchID).Scan(&state, &revision)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if state != matches.StateOpen {
			result = matches.MutationResult{Changed: false, Revision: revision, State: state}
			return nil
		}
		if err := db.QueryRow(ctx, `
			UPDATE matches SET state = 'expired', revision = revision + 1
			WHERE id = $1 AND state = 'open'
			RETURNING revision
		`, matchID).Scan(&revision); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		eventID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, NULL, 'expired', '{}'::jsonb, $3)
		`, eventID, matchID, now.UTC()); err != nil {
			return err
		}
		result = matches.MutationResult{Changed: true, Revision: revision, State: matches.StateExpired}
		return nil
	})
	if err != nil {
		return matches.MutationResult{}, err
	}
	return result, nil
}

// AutoValidateMatch moves a pending undisputed result to valid after 24 hours,
// enqueues rating-apply plus engagement jobs, and writes result-confirmed
// notifications in the same transaction.
func (s *MatchesStore) AutoValidateMatch(ctx context.Context, matchID uuid.UUID, now time.Time) (matches.MutationResult, error) {
	var result matches.MutationResult
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var (
			state    string
			friendly bool
			revision int64
		)
		err := db.QueryRow(ctx, `
			SELECT state, friendly, revision
			FROM matches WHERE id = $1 FOR UPDATE
		`, matchID).Scan(&state, &friendly, &revision)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if state != matches.StatePending {
			result = matches.MutationResult{Changed: false, Revision: revision, State: state}
			return nil
		}
		if err := db.QueryRow(ctx, `
			UPDATE matches
			SET state = 'valid', valid_at = $2, revision = revision + 1
			WHERE id = $1 AND state = 'pending'
			RETURNING revision
		`, matchID, now.UTC()).Scan(&revision); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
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
		rows, err := db.Query(ctx, `
			SELECT user_id FROM match_participants WHERE match_id = $1 ORDER BY user_id
		`, matchID)
		if err != nil {
			return err
		}
		recipients := make([]uuid.UUID, 0)
		for rows.Next() {
			var userID uuid.UUID
			if err := rows.Scan(&userID); err != nil {
				rows.Close()
				return err
			}
			recipients = append(recipients, userID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if err := insertMatchNotifications(ctx, db, matchID, matches.NotificationResultConfirmed,
			recipients, now); err != nil {
			return err
		}
		if !friendly {
			if err := enqueueJob(ctx, db, "rating_apply",
				"rating_apply:"+matchID.String(),
				map[string]any{"match_id": matchID}, now.UTC()); err != nil {
				return err
			}
		}
		if err := enqueueJob(ctx, db, "engagement_match_valid",
			"engagement_match_valid:"+matchID.String(),
			map[string]any{"match_id": matchID}, now.UTC()); err != nil {
			return err
		}
		result = matches.MutationResult{Changed: true, Revision: revision, State: matches.StateValid}
		return nil
	})
	if err != nil {
		return matches.MutationResult{}, err
	}
	return result, nil
}
