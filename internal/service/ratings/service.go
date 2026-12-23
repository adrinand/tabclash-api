package ratings

import (
	"context"
	"fmt"
	"math"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

// Store is the persistence surface needed by the rating service.
type Store interface {
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
	GetRatingApplyBatch(ctx context.Context, matchID uuid.UUID) (RatingBatch, error)
	CommitRatingBatch(ctx context.Context, batch RatingBatch, snapshots []Snapshot, changes []Change) (bool, error)
	ListLeaderboardSnapshots(ctx context.Context, groupID uuid.UUID, sport, format string) ([]SnapshotRow, error)
}

// Service applies agreed match results to group rating snapshots and serves
// group leaderboards.
type Service struct {
	store Store
}

// NewService constructs a rating service over store.
func NewService(store Store) *Service {
	return &Service{store: store}
}

// Apply reads batch inputs, computes Elo in the service, and commits under an
// optimistic consistency check. Concurrent writers trigger a fresh read.
func (s *Service) Apply(ctx context.Context, matchID uuid.UUID) error {
	if matchID == uuid.Nil {
		return fmt.Errorf("%w: match id is required", service.ErrValidation)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, err := s.store.GetRatingApplyBatch(ctx, matchID)
		if err != nil {
			return err
		}
		if len(batch.Matches) == 0 {
			return nil
		}
		snapshots, changes := applyBatch(batch)
		committed, err := s.store.CommitRatingBatch(ctx, batch, snapshots, changes)
		if err != nil {
			return err
		}
		if committed {
			return nil
		}
	}
}

func applyBatch(batch RatingBatch) ([]Snapshot, []Change) {
	state := make(map[uuid.UUID]Snapshot, len(batch.Current))
	for userID, snapshot := range batch.Current {
		state[userID] = snapshot
	}
	touched := make(map[uuid.UUID]struct{}, len(batch.Current))
	changes := make([]Change, 0)
	for _, match := range batch.Matches {
		changes = append(changes, applyMatch(match, batch.Seeds, state, touched)...)
	}
	snapshots := make([]Snapshot, 0, len(touched))
	for userID := range touched {
		snapshots = append(snapshots, state[userID])
	}
	return snapshots, changes
}

func applyMatch(match RatedMatch, seeds map[uuid.UUID]int, state map[uuid.UUID]Snapshot, touched map[uuid.UUID]struct{}) []Change {
	winnerSide, ok := matchWinnerSide(match)
	if !ok {
		return nil
	}
	for _, participant := range match.Participants {
		ensurePlayerSnapshot(state, seeds, participant.UserID)
	}
	avgA, avgB := sideAverages(match.Participants, state)
	updates := make([]participantUpdate, 0, len(match.Participants))
	for _, participant := range match.Participants {
		snapshot := state[participant.UserID]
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
		if snapshot.MatchesPlayed < ProvisionalMatches {
			k = KProvisional
		}
		updates = append(updates, participantUpdate{
			userID: participant.UserID,
			side:   participant.Side,
			before: snapshot.Rating,
			after:  int(math.Round(float64(snapshot.Rating) + k*(score-expected))),
		})
	}
	changeTime := match.SubmittedAt
	if match.ValidAt != nil {
		changeTime = *match.ValidAt
	}
	changes := make([]Change, 0, len(updates))
	for _, update := range updates {
		snapshot := state[update.userID]
		snapshot.Rating = update.after
		snapshot.MatchesPlayed++
		result := "L"
		if update.side == winnerSide {
			snapshot.Wins++
			result = "W"
		}
		snapshot.RecentForm = prependRecentForm(result, snapshot.RecentForm)
		state[update.userID] = snapshot
		touched[update.userID] = struct{}{}
		changes = append(changes, Change{
			MatchID: match.ID, UserID: update.userID,
			Before: update.before, After: update.after, CreatedAt: changeTime.UTC(),
		})
	}
	return changes
}

func ensurePlayerSnapshot(state map[uuid.UUID]Snapshot, seeds map[uuid.UUID]int, userID uuid.UUID) Snapshot {
	if snapshot, ok := state[userID]; ok {
		return snapshot
	}
	rating := int(DefaultRating)
	if seed, ok := seeds[userID]; ok {
		rating = seed
	}
	snapshot := Snapshot{UserID: userID, Rating: rating}
	state[userID] = snapshot
	return snapshot
}

func matchWinnerSide(match RatedMatch) (string, bool) {
	if len(match.Participants) == 0 || match.Final[0] == match.Final[1] {
		return "", false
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
		return "", false
	}
	if match.Final[1] > match.Final[0] {
		return "B", true
	}
	return "A", true
}

func sideAverages(participants []RatedParticipant, state map[uuid.UUID]Snapshot) (float64, float64) {
	sum := map[string]float64{}
	count := map[string]int{}
	for _, participant := range participants {
		sum[participant.Side] += float64(state[participant.UserID].Rating)
		count[participant.Side]++
	}
	return sum["A"] / float64(count["A"]), sum["B"] / float64(count["B"])
}

func prependRecentForm(result, existing string) string {
	form := result + existing
	if len(form) > 5 {
		form = form[:5]
	}
	return form
}

// Leaderboard returns the ranked group leaderboard for a sport and format to a
// current group member from persisted snapshots.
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
	for index, row := range rows {
		winRate := 0.0
		if row.MatchesPlayed > 0 {
			winRate = float64(row.Wins) / float64(row.MatchesPlayed)
		}
		leaderboard.Entries = append(leaderboard.Entries, LeaderboardEntry{
			Rank:          index + 1,
			UserID:        row.UserID,
			Name:          row.Name,
			Avatar:        row.Avatar,
			Rating:        row.Rating,
			MatchesPlayed: row.MatchesPlayed,
			Wins:          row.Wins,
			WinRate:       winRate,
			RecentForm:    row.RecentForm,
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
