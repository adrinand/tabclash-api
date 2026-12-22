package store

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	"github.com/adrinand/tabclash-api/internal/service/ratings"
)

// RatingsStore persists group rating seeds, agreed match snapshots and
// append-only rating deltas.
type RatingsStore struct {
	db DBTX
	tx *TxRunner
}

// NewRatingsStore constructs a RatingsStore over pool.
func NewRatingsStore(pool *pgxpool.Pool) *RatingsStore {
	return &RatingsStore{db: pool, tx: NewTxRunner(pool)}
}

// captureRatingSeed captures the immutable group rating seed for a player's
// first rated participation in a group, sport and format. Existing seeds are
// left untouched.
func captureRatingSeed(ctx context.Context, db DBTX, userID, groupID uuid.UUID, sport, format string) error {
	var exists bool
	if err := db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM group_rating_seeds
			WHERE user_id = $1 AND group_id = $2 AND sport = $3 AND format = $4
		)
	`, userID, groupID, sport, format).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}

	var reference float64
	if err := db.QueryRow(ctx, `
		SELECT COALESCE(
			SUM(s.rating::float8 * s.matches_played) / NULLIF(SUM(s.matches_played), 0),
			1000
		)
		FROM rating_snapshots s
		WHERE s.user_id = $1 AND s.sport = $2 AND s.format = $3
			AND s.matches_played > 0
	`, userID, sport, format).Scan(&reference); err != nil {
		return err
	}
	seed := int(math.Round(1000 + 0.75*(reference-1000)))
	_, err := db.Exec(ctx, `
		INSERT INTO group_rating_seeds (user_id, group_id, sport, format, seed)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id, group_id, sport, format) DO NOTHING
	`, userID, groupID, sport, format, seed)
	return err
}

// GetMembership exposes membership lookup for group-scoped rating reads.
func (s *RatingsStore) GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	return queryMembership(ctx, s.db, groupID, userID)
}

// ApplyPendingRatings applies the match and every earlier unapplied agreed
// match in its group chain to the persisted snapshots, writes rating changes,
// and marks the matches as rating-applied. The chain advisory lock serializes
// concurrent applications and the applied marker makes retries idempotent.
func (s *RatingsStore) ApplyPendingRatings(ctx context.Context, matchID uuid.UUID, apply ratings.ApplyFunc) error {
	now := time.Now().UTC()
	return s.tx.WithTx(ctx, func(db DBTX) error {
		var (
			groupID  uuid.UUID
			sport    string
			format   string
			state    string
			friendly bool
			applied  pgtype.Timestamptz
		)
		if err := db.QueryRow(ctx, `
			SELECT group_id, sport, format, state, friendly, rating_applied_at
			FROM matches WHERE id = $1
		`, matchID).Scan(&groupID, &sport, &format, &state, &friendly, &applied); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}
		if state != "valid" || friendly || applied.Valid {
			return nil
		}
		if _, err := db.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1)::bigint)`,
			groupID.String()+":"+sport+":"+format); err != nil {
			return err
		}

		rows, err := db.Query(ctx, `
			SELECT m.id, COALESCE(m.submitted_at, m.valid_at, m.created_at), m.valid_at,
				COALESCE(m.score::text, '{}'), p.user_id, p.side
			FROM matches m
			JOIN match_participants p ON p.match_id = m.id
			WHERE m.group_id = $1 AND m.sport = $2 AND m.format = $3
				AND m.state = 'valid' AND NOT m.friendly AND m.rating_applied_at IS NULL
			ORDER BY COALESCE(m.valid_at, m.submitted_at, m.created_at), m.id, p.user_id
		`, groupID, sport, format)
		if err != nil {
			return err
		}
		matches := make([]ratings.RatedMatch, 0)
		index := make(map[uuid.UUID]int)
		for rows.Next() {
			var (
				id        uuid.UUID
				submitted time.Time
				validAt   pgtype.Timestamptz
				scoreText string
				userID    uuid.UUID
				side      string
			)
			if err := rows.Scan(&id, &submitted, &validAt, &scoreText, &userID, &side); err != nil {
				rows.Close()
				return err
			}
			position, ok := index[id]
			if !ok {
				position = len(matches)
				index[id] = position
				matches = append(matches, ratings.RatedMatch{
					ID:          id,
					SubmittedAt: submitted.UTC(),
					ValidAt:     timePtr(validAt),
					Final:       parseFinalScore(scoreText),
				})
			}
			matches[position].Participants = append(matches[position].Participants, ratings.RatedParticipant{
				UserID: userID,
				Side:   side,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(matches) == 0 {
			return nil
		}

		current := make(map[uuid.UUID]ratings.Snapshot)
		snapshotRows, err := db.Query(ctx, `
			SELECT user_id, rating, matches_played, wins, recent_form
			FROM rating_snapshots
			WHERE group_id = $1 AND sport = $2 AND format = $3
		`, groupID, sport, format)
		if err != nil {
			return err
		}
		for snapshotRows.Next() {
			var snapshot ratings.Snapshot
			if err := snapshotRows.Scan(&snapshot.UserID, &snapshot.Rating, &snapshot.MatchesPlayed,
				&snapshot.Wins, &snapshot.RecentForm); err != nil {
				snapshotRows.Close()
				return err
			}
			current[snapshot.UserID] = snapshot
		}
		if err := snapshotRows.Err(); err != nil {
			snapshotRows.Close()
			return err
		}
		snapshotRows.Close()

		seeds := make(map[uuid.UUID]int)
		seedRows, err := db.Query(ctx, `
			SELECT user_id, seed
			FROM group_rating_seeds
			WHERE group_id = $1 AND sport = $2 AND format = $3
		`, groupID, sport, format)
		if err != nil {
			return err
		}
		for seedRows.Next() {
			var userID uuid.UUID
			var seed int
			if err := seedRows.Scan(&userID, &seed); err != nil {
				seedRows.Close()
				return err
			}
			seeds[userID] = seed
		}
		if err := seedRows.Err(); err != nil {
			seedRows.Close()
			return err
		}
		seedRows.Close()

		snapshots, changes, err := apply(matches, current, seeds)
		if err != nil {
			return err
		}
		for _, snapshot := range snapshots {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			if _, err := db.Exec(ctx, `
				INSERT INTO rating_snapshots (
					id, user_id, group_id, sport, format, rating, matches_played,
					wins, recent_form, updated_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				ON CONFLICT (user_id, group_id, sport, format) DO UPDATE SET
					rating = EXCLUDED.rating,
					matches_played = EXCLUDED.matches_played,
					wins = EXCLUDED.wins,
					recent_form = EXCLUDED.recent_form,
					updated_at = EXCLUDED.updated_at
			`, id, snapshot.UserID, groupID, sport, format, snapshot.Rating,
				snapshot.MatchesPlayed, snapshot.Wins, snapshot.RecentForm, now); err != nil {
				return err
			}
		}
		for _, change := range changes {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			createdAt := change.CreatedAt
			if createdAt.IsZero() {
				createdAt = now
			}
			if _, err := db.Exec(ctx, `
				INSERT INTO rating_changes (
					id, match_id, user_id, group_id, sport, format,
					before, after, created_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			`, id, change.MatchID, change.UserID, groupID, sport, format,
				change.Before, change.After, createdAt.UTC()); err != nil {
				return err
			}
		}
		ids := make([]string, len(matches))
		for i, match := range matches {
			ids[i] = match.ID.String()
		}
		_, err = db.Exec(ctx, `
			UPDATE matches
			SET rating_applied_at = $2
			WHERE id = ANY($1::uuid[]) AND rating_applied_at IS NULL
		`, ids, now)
		return err
	})
}

func parseFinalScore(scoreText string) [2]int {
	var payload struct {
		Final []int `json:"final"`
	}
	_ = json.Unmarshal([]byte(scoreText), &payload)
	var final [2]int
	if len(payload.Final) == 2 {
		final[0] = payload.Final[0]
		final[1] = payload.Final[1]
	}
	return final
}

// ListLeaderboardSnapshots returns persisted snapshots for current group
// members who have reached the leaderboard match minimum, ordered by the
// tiebreak rules.
func (s *RatingsStore) ListLeaderboardSnapshots(ctx context.Context, groupID uuid.UUID, sport, format string) ([]ratings.SnapshotRow, error) {
	rows, err := s.db.Query(ctx, `
		SELECT s.user_id, u.name, u.avatar, s.rating, s.matches_played, s.wins, s.recent_form
		FROM rating_snapshots s
		JOIN users u ON u.id = s.user_id AND u.deleted_at IS NULL
		JOIN memberships m ON m.group_id = s.group_id AND m.user_id = s.user_id
		JOIN groups g ON g.id = s.group_id AND g.deleted_at IS NULL
		WHERE s.group_id = $1 AND s.sport = $2 AND s.format = $3
			AND s.matches_played >= $4
		ORDER BY s.rating DESC, s.matches_played DESC, u.name ASC, s.user_id ASC
	`, groupID, sport, format, ratings.MinLeaderboardMatches)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rowsResult := make([]ratings.SnapshotRow, 0)
	for rows.Next() {
		var (
			row    ratings.SnapshotRow
			avatar pgtype.Text
		)
		if err := rows.Scan(&row.UserID, &row.Name, &avatar, &row.Rating,
			&row.MatchesPlayed, &row.Wins, &row.RecentForm); err != nil {
			return nil, err
		}
		if avatar.Valid {
			value := avatar.String
			row.Avatar = &value
		}
		rowsResult = append(rowsResult, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rowsResult, nil
}
