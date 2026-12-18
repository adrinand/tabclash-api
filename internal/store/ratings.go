package store

import (
	"context"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
)

// RatingsStore reads rating-derived data such as placement counts.
type RatingsStore struct {
	db DBTX
}

// NewRatingsStore constructs a RatingsStore over db.
func NewRatingsStore(db DBTX) *RatingsStore {
	return &RatingsStore{db: db}
}

// WithDB returns a store bound to an existing transaction or executor.
func (s *RatingsStore) WithDB(db DBTX) *RatingsStore {
	return &RatingsStore{db: db}
}

// PlacementCounts returns valid, non-excluded match and distinct opposing
// player counts grouped by sport and format.
func (s *RatingsStore) PlacementCounts(ctx context.Context, userID uuid.UUID) ([]service.PlacementCount, error) {
	rows, err := s.db.Query(ctx, `
		SELECT
			m.sport,
			m.format,
			COUNT(DISTINCT m.id)::int AS matches,
			COUNT(DISTINCT opponent.user_id)::int AS opponents
		FROM matches m
		JOIN match_participants me ON me.match_id = m.id AND me.user_id = $1
		LEFT JOIN match_participants opponent
			ON opponent.match_id = m.id AND opponent.side <> me.side
		WHERE m.state = 'valid' AND NOT m.general_excluded
		GROUP BY m.sport, m.format
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	counts := make([]service.PlacementCount, 0)
	for rows.Next() {
		var count service.PlacementCount
		if err := rows.Scan(&count.Sport, &count.Format, &count.Matches, &count.Opponents); err != nil {
			return nil, err
		}
		counts = append(counts, count)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return counts, nil
}
