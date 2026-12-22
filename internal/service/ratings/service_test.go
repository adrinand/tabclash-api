package ratings

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

type fakeStore struct {
	membership map[uuid.UUID]bool
	matches    []RatedMatch
	seeds      map[uuid.UUID]int
	snapshots  []SnapshotRow
	saved      []Snapshot
	savedDelta []Change
}

func (f *fakeStore) GetMembership(_ context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	if f.membership[userID] {
		return policy.Membership{UserID: userID, GroupID: groupID, Role: policy.RoleMember}, true, nil
	}
	return policy.Membership{}, false, nil
}

func (f *fakeStore) LoadGroupRatedMatches(context.Context, uuid.UUID, string, string) ([]RatedMatch, error) {
	return f.matches, nil
}

func (f *fakeStore) LoadGroupSeeds(context.Context, uuid.UUID, string, string) (map[uuid.UUID]int, error) {
	return f.seeds, nil
}

func (f *fakeStore) ReplaceGroupRatings(_ context.Context, _ uuid.UUID, _, _ string, snapshots []Snapshot, changes []Change) error {
	f.saved = snapshots
	f.savedDelta = changes
	return nil
}

func (f *fakeStore) ListLeaderboardSnapshots(context.Context, uuid.UUID, string, string) ([]SnapshotRow, error) {
	return f.snapshots, nil
}

func TestRecomputeSinglesAndKFactor(t *testing.T) {
	alice, bob := uuid.New(), uuid.New()
	store := &fakeStore{seeds: map[uuid.UUID]int{alice: 1000, bob: 1000}}
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		store.matches = append(store.matches, RatedMatch{
			ID:          uuid.New(),
			SubmittedAt: base.Add(time.Duration(i) * time.Hour),
			Final:       [2]int{10, 5},
			Participants: []RatedParticipant{
				{UserID: alice, Side: "A"},
				{UserID: bob, Side: "B"},
			},
		})
	}
	svc := NewService(store)
	groupID := uuid.New()
	if err := svc.Recompute(context.Background(), groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute() error = %v", err)
	}
	if len(store.saved) != 2 {
		t.Fatalf("snapshots = %+v, want 2", store.saved)
	}
	byUser := map[uuid.UUID]Snapshot{}
	for _, snap := range store.saved {
		byUser[snap.UserID] = snap
	}
	if byUser[alice].MatchesPlayed != 6 || byUser[bob].MatchesPlayed != 6 {
		t.Fatalf("matches played = %+v", store.saved)
	}
	// Expected replay: first five matches use K=40, the sixth K=24, rounding
	// after each match.
	aliceRating, bobRating := 1000.0, 1000.0
	var beforeSixth, afterSixth int
	for i := 0; i < 6; i++ {
		oldAlice, oldBob := aliceRating, bobRating
		expected := 1 / (1 + math.Pow(10, (bobRating-aliceRating)/400))
		k := 40.0
		if i >= ProvisionalMatches {
			k = KEstablished
		}
		aliceRating = math.Round(oldAlice + k*(1-expected))
		bobRating = math.Round(oldBob + k*(0-(1-expected)))
		if i == 5 {
			beforeSixth = int(math.Round(oldAlice))
			afterSixth = int(aliceRating)
		}
	}
	expectedAlice := int(aliceRating)
	if byUser[alice].Rating != expectedAlice {
		t.Errorf("alice rating = %d, want %d", byUser[alice].Rating, expectedAlice)
	}
	if byUser[bob].Rating != int(bobRating) {
		t.Errorf("bob rating = %d, want %d", byUser[bob].Rating, int(bobRating))
	}
	if len(store.savedDelta) != 12 {
		t.Errorf("rating changes = %d, want 12", len(store.savedDelta))
	}
	// The sixth match's change uses the established K factor.
	last := store.savedDelta[len(store.savedDelta)-2]
	if last.Before != beforeSixth || last.After != afterSixth {
		t.Errorf("last alice change = %+v, want %d -> %d", last, beforeSixth, afterSixth)
	}
	if !last.CreatedAt.Equal(base.Add(5 * time.Hour)) {
		t.Errorf("change createdAt = %v, want submitted_at", last.CreatedAt)
	}
}

func TestRecomputeDoublesUsesTeamAverageAndSeeds(t *testing.T) {
	a1, a2, b1, b2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	store := &fakeStore{seeds: map[uuid.UUID]int{
		a1: 1200, a2: 1000, b1: 1100, b2: 1100,
	}}
	store.matches = []RatedMatch{{
		ID:          uuid.New(),
		SubmittedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Final:       [2]int{5, 10},
		Participants: []RatedParticipant{
			{UserID: a1, Side: "A"}, {UserID: a2, Side: "A"},
			{UserID: b1, Side: "B"}, {UserID: b2, Side: "B"},
		},
	}}
	svc := NewService(store)
	if err := svc.Recompute(context.Background(), uuid.New(), "foosball", "doubles"); err != nil {
		t.Fatalf("Recompute() error = %v", err)
	}
	byUser := map[uuid.UUID]Snapshot{}
	for _, snap := range store.saved {
		byUser[snap.UserID] = snap
	}
	// Team averages are 1100 vs 1100, so expected is 0.5 and B wins +20/-20.
	if byUser[a1].Rating != 1180 || byUser[a2].Rating != 980 {
		t.Errorf("team A after loss = %d/%d, want 1180/980", byUser[a1].Rating, byUser[a2].Rating)
	}
	if byUser[b1].Rating != 1120 || byUser[b2].Rating != 1120 {
		t.Errorf("team B after win = %d/%d, want 1120/1120", byUser[b1].Rating, byUser[b2].Rating)
	}
}

func TestSeedForFormula(t *testing.T) {
	cases := []struct {
		reference float64
		want      int
	}{
		{1000, 1000},
		{1200, 1150},
		{900, 925},
		{1050, 1038},
	}
	for _, tc := range cases {
		if got := SeedFor(tc.reference); got != tc.want {
			t.Errorf("SeedFor(%v) = %d, want %d", tc.reference, got, tc.want)
		}
	}
}

func TestLeaderboardPrivacyAndForm(t *testing.T) {
	groupID, actor, outsider := uuid.New(), uuid.New(), uuid.New()
	alice, bob := uuid.New(), uuid.New()
	avatar := "https://example.com/a.png"
	store := &fakeStore{
		membership: map[uuid.UUID]bool{actor: true},
		snapshots: []SnapshotRow{
			{UserID: alice, Name: "Alice", Avatar: &avatar, Rating: 1100, MatchesPlayed: 6},
			{UserID: bob, Name: "Bob", Rating: 1050, MatchesPlayed: 6},
		},
	}
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	results := []int{0, 1, 0, 0, 1, 0} // alice wins matches 1,3,4,6
	for i, winner := range results {
		final := [2]int{10, 5}
		if winner == 1 {
			final = [2]int{5, 10}
		}
		store.matches = append(store.matches, RatedMatch{
			ID:          uuid.New(),
			SubmittedAt: base.Add(time.Duration(i) * time.Minute),
			Final:       final,
			Participants: []RatedParticipant{
				{UserID: alice, Side: "A"}, {UserID: bob, Side: "B"},
			},
		})
	}
	svc := NewService(store)
	board, err := svc.Leaderboard(context.Background(), actor, groupID, "foosball", "singles")
	if err != nil {
		t.Fatalf("Leaderboard() error = %v", err)
	}
	if len(board.Entries) != 2 {
		t.Fatalf("entries = %+v", board.Entries)
	}
	first := board.Entries[0]
	if first.Rank != 1 || first.UserID != alice || first.Rating != 1100 || first.Wins != 4 || first.MatchesPlayed != 6 {
		t.Errorf("first entry = %+v", first)
	}
	if math.Abs(first.WinRate-4.0/6.0) > 1e-9 {
		t.Errorf("win rate = %v, want 4/6", first.WinRate)
	}
	// Last five matches oldest to newest: L W W L W; newest first: W L W W L.
	if first.RecentForm != "WLWWL" {
		t.Errorf("recent form = %q, want WLWWL", first.RecentForm)
	}
	if board.Entries[1].Rank != 2 || board.Entries[1].RecentForm != "LWLLW" {
		t.Errorf("second entry = %+v", board.Entries[1])
	}

	if _, err := svc.Leaderboard(context.Background(), outsider, groupID, "foosball", "singles"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("outsider leaderboard error = %v, want ErrNotFound", err)
	}
	if _, err := svc.Leaderboard(context.Background(), actor, groupID, "chess", "singles"); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid sport error = %v, want ErrValidation", err)
	}
	if _, err := svc.Leaderboard(context.Background(), uuid.Nil, groupID, "foosball", "singles"); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("nil actor error = %v, want ErrUnauthenticated", err)
	}
}
