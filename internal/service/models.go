package service

import (
	"time"

	"github.com/google/uuid"
)

const (
	// SessionTokenBytes is the size of the raw opaque session token in bytes.
	SessionTokenBytes = 32
	// OIDCStateTTL is how long a started OIDC sign-in can be completed.
	OIDCStateTTL = 10 * time.Minute
	// MergeTokenTTL is how long a pending account merge can be confirmed.
	MergeTokenTTL = 10 * time.Minute
)

// User is the authenticated account identity needed by service handling.
type User struct {
	ID                 uuid.UUID
	Name               string
	Email              *string
	Avatar             *string
	LeaderboardOptIn   bool
	GeneralBoardStatus string
	IsPlatformAdmin    bool
}

// Identity is a linked sign-in provider (never exposes provider subjects).
type Identity struct {
	Provider string `json:"provider"`
}

// PlacementCount is the raw valid-match and distinct-opponent count for one
// sport and format returned by the ratings store.
type PlacementCount struct {
	Sport     string
	Format    string
	Matches   int
	Opponents int
}

// PlacementProgress is a player's general-board placement progress for one
// sport and format.
type PlacementProgress struct {
	Sport             string `json:"sport"`
	Format            string `json:"format"`
	Matches           int    `json:"matches"`
	Opponents         int    `json:"opponents"`
	MatchesRequired   int    `json:"matches_required"`
	OpponentsRequired int    `json:"opponents_required"`
	Placed            bool   `json:"placed"`
}

// Me is the API representation of the current user.
type Me struct {
	ID                 uuid.UUID           `json:"id"`
	Name               string              `json:"name"`
	Email              *string             `json:"email"`
	Avatar             *string             `json:"avatar"`
	Identities         []Identity          `json:"identities"`
	LeaderboardOptIn   bool                `json:"leaderboard_opt_in"`
	GeneralBoardStatus string              `json:"general_board_status"`
	IsPlatformAdmin    bool                `json:"is_platform_admin"`
	Placement          []PlacementProgress `json:"placement"`
}

// Session is a server-side session row. ID is the SHA-256 hash of the raw
// session token; the raw token only exists in the cookie.
type Session struct {
	ID         []byte
	UserID     uuid.UUID
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastSeenAt time.Time
}

// SessionUser is a resolved session and its authenticated user.
type SessionUser struct {
	Session Session
	User    User
}

// AuthState is returned after authenticating a request.
type AuthState struct {
	Session   Session
	User      User
	Refreshed bool
}

// OIDCLoginResult is either a new session or a pending merge confirmation.
type OIDCLoginResult struct {
	SessionToken     string
	SessionExpiresAt time.Time
	MergeToken       string
	MergeEmail       string
}

// PendingMerge reports whether the login must be confirmed as a merge.
func (r OIDCLoginResult) PendingMerge() bool {
	return r.MergeToken != ""
}
