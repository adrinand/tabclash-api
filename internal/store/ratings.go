package store

import (
	"context"
	"math"

	"github.com/google/uuid"
)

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
