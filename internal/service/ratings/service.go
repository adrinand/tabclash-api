package ratings

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
)

// Service replays group rating chains and serves group leaderboards.
type Service struct {
	store Store
}

// NewService constructs a rating service over store.
func NewService(store Store) *Service {
	return &Service{store: store}
}

// Recompute replays the full group chain for one sport and format and replaces
// its derived snapshots and deltas. Replay is deterministic and idempotent.
func (s *Service) Recompute(ctx context.Context, groupID uuid.UUID, sport, format string) error {
	if groupID == uuid.Nil || !ValidSport(sport) || !ValidFormat(format) {
		return fmt.Errorf("%w: invalid rating chain", service.ErrValidation)
	}
	matches, err := s.store.LoadGroupRatedMatches(ctx, groupID, sport, format)
	if err != nil {
		return err
	}
	seeds, err := s.store.LoadGroupSeeds(ctx, groupID, sport, format)
	if err != nil {
		return err
	}

	current := make(map[uuid.UUID]float64)
	played := make(map[uuid.UUID]int)
	order := make([]uuid.UUID, 0)
	ensureUser := func(userID uuid.UUID) {
		if _, ok := current[userID]; ok {
			return
		}
		if seed, ok := seeds[userID]; ok {
			current[userID] = float64(seed)
		} else {
			current[userID] = DefaultRating
		}
		played[userID] = 0
		order = append(order, userID)
	}

	changes := make([]Change, 0)
	for _, match := range matches {
		if len(match.Participants) == 0 || match.Final[0] == match.Final[1] {
			continue
		}
		hasA, hasB := false, false
		for _, participant := range match.Participants {
			if participant.Side == "A" {
				hasA = true
			}
			if participant.Side == "B" {
				hasB = true
			}
		}
		if !hasA || !hasB {
			continue
		}
		winnerSide := "A"
		if match.Final[1] > match.Final[0] {
			winnerSide = "B"
		}
		for _, participant := range match.Participants {
			ensureUser(participant.UserID)
		}

		sideRating := map[string]float64{}
		sideCount := map[string]int{}
		for _, participant := range match.Participants {
			sideRating[participant.Side] += current[participant.UserID]
			sideCount[participant.Side]++
		}
		avgA := sideRating["A"] / float64(sideCount["A"])
		avgB := sideRating["B"] / float64(sideCount["B"])

		before := make(map[uuid.UUID]int, len(match.Participants))
		after := make(map[uuid.UUID]int, len(match.Participants))
		for _, participant := range match.Participants {
			oldRating := current[participant.UserID]
			before[participant.UserID] = int(math.Round(oldRating))
			myAvg, oppAvg := avgA, avgB
			if participant.Side == "B" {
				myAvg, oppAvg = avgB, avgA
			}
			expected := 1 / (1 + math.Pow(10, (oppAvg-myAvg)/400))
			score := 0.0
			if participant.Side == winnerSide {
				score = 1.0
			}
			k := KEstablished
			if played[participant.UserID] < ProvisionalMatches {
				k = KProvisional
			}
			after[participant.UserID] = int(math.Round(oldRating + k*(score-expected)))
		}

		changeTime := match.SubmittedAt
		if match.ValidAt != nil {
			changeTime = *match.ValidAt
		}
		for _, participant := range match.Participants {
			if after[participant.UserID] == before[participant.UserID] {
				// Still count the match and emit a zero-delta change for history.
			}
			current[participant.UserID] = float64(after[participant.UserID])
			played[participant.UserID]++
			changes = append(changes, Change{
				MatchID:   match.ID,
				UserID:    participant.UserID,
				Before:    before[participant.UserID],
				After:     after[participant.UserID],
				CreatedAt: changeTime.UTC(),
			})
		}
	}

	snapshots := make([]Snapshot, 0, len(order))
	for _, userID := range order {
		snapshots = append(snapshots, Snapshot{
			UserID:        userID,
			Rating:        int(math.Round(current[userID])),
			MatchesPlayed: played[userID],
		})
	}
	if len(snapshots) == 0 {
		snapshots = []Snapshot{}
	}
	sort.SliceStable(snapshots, func(i, j int) bool {
		return snapshots[i].UserID.String() < snapshots[j].UserID.String()
	})
	return s.store.ReplaceGroupRatings(ctx, groupID, sport, format, snapshots, changes)
}

// Leaderboard returns the ranked group leaderboard for a sport and format to a
// current group member.
func (s *Service) Leaderboard(ctx context.Context, actorID, groupID uuid.UUID, sport, format string) (Leaderboard, error) {
	if actorID == uuid.Nil {
		return Leaderboard{}, service.ErrUnauthenticated
	}
	if err := ValidateSportFormat(sport, format); err != nil {
		return Leaderboard{}, err
	}
	if _, ok, err := s.store.GetMembership(ctx, groupID, actorID); err != nil {
		return Leaderboard{}, err
	} else if !ok {
		return Leaderboard{}, service.ErrNotFound
	}

	rows, err := s.store.ListLeaderboardSnapshots(ctx, groupID, sport, format)
	if err != nil {
		return Leaderboard{}, err
	}
	leaderboard := Leaderboard{
		GroupID: groupID,
		Sport:   sport,
		Format:  format,
		Entries: make([]LeaderboardEntry, 0, len(rows)),
	}
	if len(rows) == 0 {
		return leaderboard, nil
	}

	matches, err := s.store.LoadGroupRatedMatches(ctx, groupID, sport, format)
	if err != nil {
		return Leaderboard{}, err
	}
	wins := make(map[uuid.UUID]int)
	form := make(map[uuid.UUID][]string)
	for _, match := range matches {
		if match.Final[0] == match.Final[1] {
			continue
		}
		winnerSide := "A"
		if match.Final[1] > match.Final[0] {
			winnerSide = "B"
		}
		for _, participant := range match.Participants {
			if participant.Side == winnerSide {
				wins[participant.UserID]++
				form[participant.UserID] = append(form[participant.UserID], "W")
			} else {
				form[participant.UserID] = append(form[participant.UserID], "L")
			}
		}
	}

	for index, row := range rows {
		recent := form[row.UserID]
		if len(recent) > 5 {
			recent = recent[len(recent)-5:]
		}
		formString := make([]string, 0, len(recent))
		for i := len(recent) - 1; i >= 0; i-- {
			formString = append(formString, recent[i])
		}
		winRate := 0.0
		if row.MatchesPlayed > 0 {
			winRate = float64(wins[row.UserID]) / float64(row.MatchesPlayed)
		}
		leaderboard.Entries = append(leaderboard.Entries, LeaderboardEntry{
			Rank:          index + 1,
			UserID:        row.UserID,
			Name:          row.Name,
			Avatar:        row.Avatar,
			Rating:        row.Rating,
			MatchesPlayed: row.MatchesPlayed,
			Wins:          wins[row.UserID],
			WinRate:       winRate,
			RecentForm:    strings.Join(formString, ""),
		})
	}
	return leaderboard, nil
}

// ValidSport reports whether sport is supported.
func ValidSport(sport string) bool {
	return sport == "foosball" || sport == "table_tennis"
}

// ValidFormat reports whether format is supported.
func ValidFormat(format string) bool {
	return format == "singles" || format == "doubles"
}

// ValidateSportFormat validates both match dimensions.
func ValidateSportFormat(sport, format string) error {
	if !ValidSport(sport) || !ValidFormat(format) {
		return fmt.Errorf("%w: sport and format must be valid", service.ErrValidation)
	}
	return nil
}

// SeedFor computes the immutable group seed from a reference rating.
func SeedFor(reference float64) int {
	return int(math.Round(1000 + SeedShrink*(reference-1000)))
}

// WeekBoundary is a helper used by tests to ensure UTC normalization.
var _ = time.UTC
