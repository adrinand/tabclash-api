// Package placement implements general-board placement progress rules.
package placement

import (
	"context"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
)

// RatingsStore is the read contract for rating-derived placement counts.
type RatingsStore interface {
	PlacementCounts(ctx context.Context, userID uuid.UUID) ([]service.PlacementCount, error)
}

const (
	// MatchesRequired is the number of valid non-excluded matches needed to
	// complete general-board placement in a sport and format.
	MatchesRequired = 10
	// OpponentsRequired is the number of distinct opponents needed to complete
	// general-board placement in a sport and format.
	OpponentsRequired = 5
)

var combinations = []struct {
	sport  string
	format string
}{
	{sport: "foosball", format: "singles"},
	{sport: "foosball", format: "doubles"},
	{sport: "table_tennis", format: "singles"},
	{sport: "table_tennis", format: "doubles"},
}

// Service computes general-board placement progress.
type Service struct {
	ratings RatingsStore
}

// NewService constructs a placement Service over ratings.
func NewService(ratings RatingsStore) *Service {
	return &Service{ratings: ratings}
}

// Progress returns placement progress for every supported sport and format
// combination.
func (s *Service) Progress(ctx context.Context, userID uuid.UUID) ([]service.PlacementProgress, error) {
	counts, err := s.ratings.PlacementCounts(ctx, userID)
	if err != nil {
		return nil, err
	}
	return progress(counts), nil
}

func progress(counts []service.PlacementCount) []service.PlacementProgress {
	type progressKey struct {
		sport  string
		format string
	}
	byKey := make(map[progressKey]service.PlacementCount, len(counts))
	for _, count := range counts {
		byKey[progressKey{sport: count.Sport, format: count.Format}] = count
	}

	result := make([]service.PlacementProgress, 0, len(combinations))
	for _, combination := range combinations {
		count := byKey[progressKey{sport: combination.sport, format: combination.format}]
		result = append(result, service.PlacementProgress{
			Sport:             combination.sport,
			Format:            combination.format,
			Matches:           count.Matches,
			Opponents:         count.Opponents,
			MatchesRequired:   MatchesRequired,
			OpponentsRequired: OpponentsRequired,
			Placed:            count.Matches >= MatchesRequired && count.Opponents >= OpponentsRequired,
		})
	}
	return result
}
