package placement

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
)

type fakeRatingsStore struct {
	counts []service.PlacementCount
	err    error
	userID uuid.UUID
	calls  int
}

func (f *fakeRatingsStore) PlacementCounts(_ context.Context, userID uuid.UUID) ([]service.PlacementCount, error) {
	f.calls++
	f.userID = userID
	return f.counts, f.err
}

func TestProgressReportsAllCombinationsAndRequirements(t *testing.T) {
	if MatchesRequired != 10 || OpponentsRequired != 5 {
		t.Fatalf("requirements = %d/%d, want 10/5", MatchesRequired, OpponentsRequired)
	}

	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	ratings := &fakeRatingsStore{counts: []service.PlacementCount{
		{Sport: "foosball", Format: "singles", Matches: MatchesRequired, Opponents: OpponentsRequired},
		{Sport: "foosball", Format: "doubles", Matches: MatchesRequired - 1, Opponents: OpponentsRequired},
		{Sport: "table_tennis", Format: "singles", Matches: MatchesRequired, Opponents: OpponentsRequired - 1},
	}}

	placement, err := NewService(ratings).Progress(context.Background(), userID)
	if err != nil {
		t.Fatalf("Progress() error = %v", err)
	}
	if ratings.calls != 1 || ratings.userID != userID {
		t.Errorf("PlacementCounts calls = %d user = %v, want 1 for %v", ratings.calls, ratings.userID, userID)
	}
	if len(placement) != len(combinations) {
		t.Fatalf("Progress() entries = %d, want %d", len(placement), len(combinations))
	}

	bySportFormat := make(map[string]service.PlacementProgress)
	for _, entry := range placement {
		bySportFormat[entry.Sport+"/"+entry.Format] = entry
		if entry.MatchesRequired != MatchesRequired || entry.OpponentsRequired != OpponentsRequired {
			t.Errorf("requirements = %+v, want %d/%d", entry, MatchesRequired, OpponentsRequired)
		}
	}
	if got := bySportFormat["foosball/singles"]; got.Matches != MatchesRequired || got.Opponents != OpponentsRequired || !got.Placed {
		t.Errorf("foosball/singles = %+v, want placed at threshold", got)
	}
	if got := bySportFormat["foosball/doubles"]; got.Matches != MatchesRequired-1 || got.Opponents != OpponentsRequired || got.Placed {
		t.Errorf("foosball/doubles = %+v, want unplaced with enough opponents only", got)
	}
	if got := bySportFormat["table_tennis/singles"]; got.Matches != MatchesRequired || got.Opponents != OpponentsRequired-1 || got.Placed {
		t.Errorf("table_tennis/singles = %+v, want unplaced with enough matches only", got)
	}
	if got := bySportFormat["table_tennis/doubles"]; got.Matches != 0 || got.Opponents != 0 || got.Placed {
		t.Errorf("table_tennis/doubles = %+v, want unplaced zeroes", got)
	}
}

func TestProgressPropagatesStoreError(t *testing.T) {
	ratings := &fakeRatingsStore{err: errors.New("ratings unavailable")}
	if _, err := NewService(ratings).Progress(context.Background(), uuid.New()); err == nil {
		t.Fatal("Progress() error = nil, want error")
	}
}
