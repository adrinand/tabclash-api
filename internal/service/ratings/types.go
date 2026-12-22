// Package ratings implements the group-only Elo replay engine and group
// leaderboard reads.
package ratings

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service/policy"
)

const (
	// ProvisionalMatches is the number of valid matches a player's group chain
	// plays with KProvisional before switching to KEstablished.
	ProvisionalMatches = 5
	// KProvisional is the K factor for the first five matches in a chain.
	KProvisional = 40.0
	// KEstablished is the K factor after the provisional period.
	KEstablished = 24.0
	// MinLeaderboardMatches is the minimum number of valid matches before a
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

// RatedMatch is one valid non-friendly group match in replay order.
type RatedMatch struct {
	ID           uuid.UUID
	SubmittedAt  time.Time
	ValidAt      *time.Time
	Final        [2]int
	Participants []RatedParticipant
}

// Snapshot is the derived latest rating for one player's chain.
type Snapshot struct {
	UserID        uuid.UUID
	Rating        int
	MatchesPlayed int
}

// Change is one rating delta emitted for a match.
type Change struct {
	MatchID   uuid.UUID
	UserID    uuid.UUID
	Before    int
	After     int
	CreatedAt time.Time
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
}

// Store is the persistence surface needed by the rating service.
type Store interface {
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
	LoadGroupRatedMatches(ctx context.Context, groupID uuid.UUID, sport, format string) ([]RatedMatch, error)
	LoadGroupSeeds(ctx context.Context, groupID uuid.UUID, sport, format string) (map[uuid.UUID]int, error)
	ReplaceGroupRatings(ctx context.Context, groupID uuid.UUID, sport, format string, snapshots []Snapshot, changes []Change) error
	ListLeaderboardSnapshots(ctx context.Context, groupID uuid.UUID, sport, format string) ([]SnapshotRow, error)
}

// GroupMembershipReader is the subset needed by leaderboard and rivalry reads.
type GroupMembershipReader interface {
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
}
