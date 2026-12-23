// Package ratings implements the group-only Elo engine and leaderboard reads.
package ratings

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service/policy"
)

const (
	// ProvisionalMatches is the number of agreed matches a player's group chain
	// plays with KProvisional before switching to KEstablished.
	ProvisionalMatches = 5
	// KProvisional is the K factor for the first five matches in a chain.
	KProvisional = 40.0
	// KEstablished is the K factor after the provisional period.
	KEstablished = 24.0
	// MinLeaderboardMatches is the minimum number of agreed matches before a
	// player appears on a group leaderboard.
	MinLeaderboardMatches = 5
	// DefaultRating is the rating used when no prior group rating exists.
	DefaultRating = 1000.0
	// SeedShrink is the shrink factor applied to the reference rating.
	SeedShrink = 0.75
)

// RatedParticipant is a participant of a rated match.
type RatedParticipant struct {
	UserID uuid.UUID
	Side   string
}

// RatedMatch is one agreed, valid, non-friendly group match waiting to be
// applied to its group rating chain.
type RatedMatch struct {
	ID           uuid.UUID
	SubmittedAt  time.Time
	ValidAt      *time.Time
	Final        [2]int
	Participants []RatedParticipant
}

// Snapshot is the persisted group rating state for one player's chain.
type Snapshot struct {
	UserID        uuid.UUID
	Rating        int
	MatchesPlayed int
	Wins          int
	RecentForm    string
}

// Change is one rating delta emitted for a match.
type Change struct {
	MatchID   uuid.UUID
	UserID    uuid.UUID
	Before    int
	After     int
	CreatedAt time.Time
}

// RatingBatch is the store state needed to compute one incremental rating update.
type RatingBatch struct {
	GroupID uuid.UUID
	Sport   string
	Format  string
	Matches []RatedMatch
	Current map[uuid.UUID]Snapshot
	Seeds   map[uuid.UUID]int
}

type participantUpdate struct {
	userID uuid.UUID
	side   string
	before int
	after  int
}

// LeaderboardEntry is one ranked player on a group leaderboard.
type LeaderboardEntry struct {
	Rank          int       `json:"rank"`
	UserID        uuid.UUID `json:"user_id"`
	Name          string    `json:"name"`
	Avatar        *string   `json:"avatar"`
	Rating        int       `json:"rating"`
	MatchesPlayed int       `json:"matches_played"`
	Wins          int       `json:"wins"`
	WinRate       float64   `json:"win_rate"`
	RecentForm    string    `json:"recent_form"`
}

// Leaderboard is a group leaderboard for one sport and format.
type Leaderboard struct {
	GroupID uuid.UUID          `json:"group_id"`
	Sport   string             `json:"sport"`
	Format  string             `json:"format"`
	Entries []LeaderboardEntry `json:"entries"`
}

// SnapshotRow is a stored snapshot joined with the player's display fields.
type SnapshotRow struct {
	UserID        uuid.UUID
	Name          string
	Avatar        *string
	Rating        int
	MatchesPlayed int
	Wins          int
	RecentForm    string
}

// Store is the persistence surface needed by the rating service.
type Store interface {
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
	GetRatingApplyBatch(ctx context.Context, matchID uuid.UUID) (RatingBatch, error)
	CommitRatingBatch(ctx context.Context, batch RatingBatch, snapshots []Snapshot, changes []Change) (bool, error)
	ListLeaderboardSnapshots(ctx context.Context, groupID uuid.UUID, sport, format string) ([]SnapshotRow, error)
}

// GroupMembershipReader is the subset needed by leaderboard and rivalry reads.
type GroupMembershipReader interface {
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
}
