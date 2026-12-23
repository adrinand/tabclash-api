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
	membership    map[uuid.UUID]bool
	pending       []RatedMatch
	applied       map[uuid.UUID]bool
	snapshots     map[uuid.UUID]Snapshot
	seeds         map[uuid.UUID]int
	changes       []Change
	rows          []SnapshotRow
	commitCalls   int
	commitRetries int
}

func (f *fakeStore) GetMembership(_ context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	if f.membership[userID] {
		return policy.Membership{UserID: userID, GroupID: groupID, Role: policy.RoleMember}, true, nil
	}
	return policy.Membership{}, false, nil
}

func (f *fakeStore) GetRatingApplyBatch(_ context.Context, matchID uuid.UUID) (RatingBatch, error) {
	unapplied := make([]RatedMatch, 0)
	if !f.applied[matchID] {
		for _, match := range f.pending {
			if !f.applied[match.ID] {
				unapplied = append(unapplied, match)
			}
		}
	}
	current := make(map[uuid.UUID]Snapshot, len(f.snapshots))
	for id, snapshot := range f.snapshots {
		current[id] = snapshot
	}
	seeds := make(map[uuid.UUID]int, len(f.seeds))
	for id, seed := range f.seeds {
		seeds[id] = seed
	}
	return RatingBatch{Matches: unapplied, Current: current, Seeds: seeds}, nil
}

func (f *fakeStore) CommitRatingBatch(_ context.Context, batch RatingBatch, snapshots []Snapshot, changes []Change) (bool, error) {
	f.commitCalls++
	if f.commitRetries > 0 {
		f.commitRetries--
		return false, nil
	}
	if f.snapshots == nil {
		f.snapshots = map[uuid.UUID]Snapshot{}
	}
	for _, snapshot := range snapshots {
		f.snapshots[snapshot.UserID] = snapshot
	}
	f.changes = append(f.changes, changes...)
	if f.applied == nil {
		f.applied = map[uuid.UUID]bool{}
	}
	for _, match := range batch.Matches {
		f.applied[match.ID] = true
	}
	return true, nil
}

func (f *fakeStore) ListLeaderboardSnapshots(context.Context, uuid.UUID, string, string) ([]SnapshotRow, error) {
	return f.rows, nil
}

func TestApplySinglesAndKFactor(t *testing.T) {
	alice, bob := uuid.New(), uuid.New()
	store := &fakeStore{seeds: map[uuid.UUID]int{alice: 1000, bob: 1000}}
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		store.pending = append(store.pending, RatedMatch{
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
	if err := svc.Apply(context.Background(), store.pending[len(store.pending)-1].ID); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	aliceSnapshot, bobSnapshot := store.snapshots[alice], store.snapshots[bob]
	if aliceSnapshot.MatchesPlayed != 6 || bobSnapshot.MatchesPlayed != 6 {
		t.Fatalf("snapshots = %+v", store.snapshots)
	}

	// Expected incremental Elo: first five matches use K=40, the sixth K=24,
	// rounding after each match.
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
	if aliceSnapshot.Rating != int(aliceRating) || bobSnapshot.Rating != int(bobRating) {
		t.Errorf("ratings = %d/%d, want %d/%d", aliceSnapshot.Rating, bobSnapshot.Rating, int(aliceRating), int(bobRating))
	}
	if aliceSnapshot.Wins != 6 || bobSnapshot.Wins != 0 {
		t.Errorf("wins = alice %d bob %d, want 6/0", aliceSnapshot.Wins, bobSnapshot.Wins)
	}
	if aliceSnapshot.RecentForm != "WWWWW" || bobSnapshot.RecentForm != "LLLLL" {
		t.Errorf("recent forms = %q/%q, want WWWWW/LLLLL", aliceSnapshot.RecentForm, bobSnapshot.RecentForm)
	}
	if len(store.changes) != 12 {
		t.Errorf("rating changes = %d, want 12", len(store.changes))
	}
	last := store.changes[len(store.changes)-2]
	if last.Before != beforeSixth || last.After != afterSixth {
		t.Errorf("last alice change = %+v, want %d -> %d", last, beforeSixth, afterSixth)
	}
	if !last.CreatedAt.Equal(base.Add(5 * time.Hour)) {
		t.Errorf("change createdAt = %v, want submitted_at", last.CreatedAt)
	}

	// A replay of the same match is a no-op.
	beforeChanges := len(store.changes)
	if err := svc.Apply(context.Background(), store.pending[0].ID); err != nil {
		t.Fatalf("Apply(replay) error = %v", err)
	}
	if len(store.changes) != beforeChanges || store.snapshots[alice] != aliceSnapshot {
		t.Errorf("replay changed rating state: %+v", store.snapshots[alice])
	}
}

func TestApplyDoublesUsesTeamAverageAndSeeds(t *testing.T) {
	a1, a2, b1, b2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	store := &fakeStore{seeds: map[uuid.UUID]int{
		a1: 1200, a2: 1000, b1: 1100, b2: 1100,
	}}
	match := RatedMatch{
		ID:          uuid.New(),
		SubmittedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Final:       [2]int{5, 10},
		Participants: []RatedParticipant{
			{UserID: a1, Side: "A"}, {UserID: a2, Side: "A"},
			{UserID: b1, Side: "B"}, {UserID: b2, Side: "B"},
		},
	}
	store.pending = []RatedMatch{match}
	svc := NewService(store)
	if err := svc.Apply(context.Background(), match.ID); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	// Team averages are 1100 vs 1100, so expected is 0.5 and B wins +20/-20.
	if store.snapshots[a1].Rating != 1180 || store.snapshots[a2].Rating != 980 {
		t.Errorf("team A after loss = %d/%d, want 1180/980", store.snapshots[a1].Rating, store.snapshots[a2].Rating)
	}
	if store.snapshots[b1].Rating != 1120 || store.snapshots[b2].Rating != 1120 {
		t.Errorf("team B after win = %d/%d, want 1120/1120", store.snapshots[b1].Rating, store.snapshots[b2].Rating)
	}
}

func TestApplyUsesExistingSnapshotAndUpdatesForm(t *testing.T) {
	alice, bob := uuid.New(), uuid.New()
	store := &fakeStore{
		seeds: map[uuid.UUID]int{alice: 1000, bob: 1000},
		snapshots: map[uuid.UUID]Snapshot{
			alice: {UserID: alice, Rating: 1050, MatchesPlayed: 5, Wins: 3, RecentForm: "WLW"},
			bob:   {UserID: bob, Rating: 950, MatchesPlayed: 5, Wins: 1, RecentForm: "LLW"},
		},
	}
	match := RatedMatch{
		ID:          uuid.New(),
		SubmittedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		Final:       [2]int{10, 8},
		Participants: []RatedParticipant{
			{UserID: alice, Side: "A"},
			{UserID: bob, Side: "B"},
		},
	}
	store.pending = []RatedMatch{match}
	if err := NewService(store).Apply(context.Background(), match.ID); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	aliceAfter := store.snapshots[alice]
	if aliceAfter.MatchesPlayed != 6 || aliceAfter.Wins != 4 || aliceAfter.RecentForm != "WWLW" {
		t.Errorf("alice snapshot = %+v, want matches 6 wins 4 form WWLW", aliceAfter)
	}
	if bobAfter := store.snapshots[bob]; bobAfter.MatchesPlayed != 6 || bobAfter.Wins != 1 || bobAfter.RecentForm != "LLLW" {
		t.Errorf("bob snapshot = %+v, want matches 6 wins 1 form LLLW", bobAfter)
	}
}

func TestApplyRetriesWhenCommitSeesConcurrentChange(t *testing.T) {
	alice, bob := uuid.New(), uuid.New()
	store := &fakeStore{
		seeds:         map[uuid.UUID]int{alice: 1000, bob: 1000},
		commitRetries: 1,
		pending: []RatedMatch{{
			ID:          uuid.New(),
			SubmittedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
			Final:       [2]int{10, 7},
			Participants: []RatedParticipant{
				{UserID: alice, Side: "A"}, {UserID: bob, Side: "B"},
			},
		}},
	}
	if err := NewService(store).Apply(context.Background(), store.pending[0].ID); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if store.commitCalls != 2 || len(store.changes) != 2 {
		t.Errorf("commit calls = %d changes = %d, want 2 calls and 2 persisted changes", store.commitCalls, len(store.changes))
	}
	if store.snapshots[alice].Rating != 1020 || store.snapshots[bob].Rating != 980 {
		t.Errorf("snapshots after retry = %+v, %+v", store.snapshots[alice], store.snapshots[bob])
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

func TestLeaderboardReadsSnapshotsAndPrivacy(t *testing.T) {
	groupID, actor, outsider := uuid.New(), uuid.New(), uuid.New()
	alice, bob := uuid.New(), uuid.New()
	avatar := "https://example.com/a.png"
	store := &fakeStore{
		membership: map[uuid.UUID]bool{actor: true},
		rows: []SnapshotRow{
			{UserID: alice, Name: "Alice", Avatar: &avatar, Rating: 1100, MatchesPlayed: 6, Wins: 4, RecentForm: "WLWWL"},
			{UserID: bob, Name: "Bob", Rating: 1050, MatchesPlayed: 6, Wins: 2, RecentForm: "LWLLW"},
		},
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
	if first.RecentForm != "WLWWL" {
		t.Errorf("recent form = %q, want WLWWL", first.RecentForm)
	}
	if board.Entries[1].Rank != 2 || board.Entries[1].Wins != 2 || board.Entries[1].RecentForm != "LWLLW" {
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
	if err := svc.Apply(context.Background(), uuid.Nil); !errors.Is(err, service.ErrValidation) {
		t.Errorf("nil match Apply error = %v, want ErrValidation", err)
	}
}
