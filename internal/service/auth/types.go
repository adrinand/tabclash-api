package auth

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
	ID       uuid.UUID
	Name     string
	Email    *string
	Avatar   *string
	Timezone string
}

// Identity is a linked sign-in provider (never exposes provider subjects).
type Identity struct {
	Provider string `json:"provider"`
}

// Me is the API representation of the current user.
type Me struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Email      *string    `json:"email"`
	Avatar     *string    `json:"avatar"`
	Identities []Identity `json:"identities"`
	Timezone   string     `json:"timezone"`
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
