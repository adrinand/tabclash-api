// Package matches implements group match lobbies, verification, disputes, and
// admin resolution using the shared policy service.
package matches

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service/groups"
)

const (
	SportFoosball    = groups.SportFoosball
	SportTableTennis = groups.SportTableTennis

	FormatSingles = "singles"
	FormatDoubles = "doubles"

	StateOpen     = "open"
	StateExpired  = "expired"
	StatePending  = "pending"
	StateDisputed = "disputed"
	StateValid    = "valid"
	StateVoided   = "voided"

	SideA = "A"
	SideB = "B"

	DefaultListLimit = 20
	MaxListLimit     = 100

	// Global minimum durations measured from the latest lobby join.
	MinFoosballDuration    = 60 * time.Second
	MinTableTennisDuration = 120 * time.Second

	DefaultReminderAfter     = 6 * time.Hour
	DefaultExpiryAfter       = 72 * time.Hour
	DefaultAutoValidateAfter = 24 * time.Hour
	DisputeStatusOpen        = "open"
	DisputeStatusResolved    = "resolved"
	DisputeResolutionValid   = "valid"
	DisputeResolutionVoided  = "voided"

	NotificationResultSubmitted = "result_submitted"
	NotificationResultConfirmed = "result_confirmed"
	NotificationResultVoided    = "result_voided"
	NotificationMatchReminder   = "match_reminder"
	NotificationMatchDisputed   = "match_disputed"
)

// Timings configures open-match reminder/expiry and pending auto-validation
// deadlines. Non-positive durations use the defaults.
type Timings struct {
	ReminderAfter     time.Duration
	ExpiryAfter       time.Duration
	AutoValidateAfter time.Duration
}

// Score is a match result: Final contains games won per side and Games holds
// per-game points when best_of > 1.
type Score struct {
	Final []int   `json:"final"`
	Games [][]int `json:"games,omitempty"`
}

// Participant is one player in a match.
type Participant struct {
	UserID            uuid.UUID  `json:"user_id"`
	Name              string     `json:"name"`
	Avatar            *string    `json:"avatar"`
	Side              string     `json:"side"`
	AcceptedAt        *time.Time `json:"accepted_at"`
	GroupMemberAtPlay bool       `json:"-"`
}

// Match is the match view shared by list items, detail, and realtime
// snapshots. Detail adds events, dispute state and an optional private
// head-to-head snippet.
type Match struct {
	ID             uuid.UUID     `json:"id"`
	GroupID        uuid.UUID     `json:"group_id"`
	CreatedBy      uuid.UUID     `json:"created_by"`
	SubmittedBy    *uuid.UUID    `json:"submitted_by"`
	Sport          string        `json:"sport"`
	Format         string        `json:"format"`
	State          string        `json:"state"`
	BestOf         int           `json:"best_of"`
	Score          *Score        `json:"score"`
	Friendly       bool          `json:"friendly"`
	ConfirmedBy    *uuid.UUID    `json:"confirmed_by,omitempty"`
	ConfirmedAt    *time.Time    `json:"confirmed_at,omitempty"`
	HasOpenDispute bool          `json:"has_open_dispute"`
	Revision       int64         `json:"revision"`
	CreatedAt      time.Time     `json:"created_at"`
	SubmittedAt    *time.Time    `json:"submitted_at"`
	ValidAt        *time.Time    `json:"valid_at"`
	ReminderAt     time.Time     `json:"-"`
	ExpiryAt       time.Time     `json:"-"`
	Participants   []Participant `json:"participants"`
	OpenSlots      []string      `json:"open_slots"`
}

// Event is one entry in a match's timeline.
type Event struct {
	ID        uuid.UUID       `json:"id"`
	Type      string          `json:"type"`
	ActorID   *uuid.UUID      `json:"actor_id"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
}

// Dispute records why a pending result entered the disputed state and how the
// group owner/admin resolved it.
type Dispute struct {
	ID         uuid.UUID  `json:"id"`
	MatchID    uuid.UUID  `json:"match_id"`
	OpenedBy   uuid.UUID  `json:"opened_by"`
	Reason     string     `json:"reason"`
	Status     string     `json:"status"`
	Resolution *string    `json:"resolution"`
	ResolvedBy *uuid.UUID `json:"resolved_by"`
	ResolvedAt *time.Time `json:"resolved_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

// RivalryOpponent is one opponent line in a match's private head-to-head
// snippet.
type RivalryOpponent struct {
	UserID   uuid.UUID `json:"user_id"`
	Name     string    `json:"name"`
	Meetings int       `json:"meetings"`
	Wins     int       `json:"wins"`
	Losses   int       `json:"losses"`
}

// HeadToHeadSnippet is the participant's private rivalry summary for a match's
// group, sport, and format.
type HeadToHeadSnippet struct {
	GroupID   uuid.UUID         `json:"group_id"`
	Sport     string            `json:"sport"`
	Format    string            `json:"format"`
	Opponents []RivalryOpponent `json:"opponents"`
}

// MatchDetail is a match with its event timeline and optional private or
// dispute state.
type MatchDetail struct {
	Match
	Events      []Event            `json:"events"`
	OpenDispute *Dispute           `json:"open_dispute"`
	HeadToHead  *HeadToHeadSnippet `json:"head_to_head,omitempty"`
	CanResolve  bool               `json:"can_resolve"`
	CanEdit     bool               `json:"can_edit"`
}

// MutationResult reports whether a store transaction changed match detail and
// the resulting revision and state.
type MutationResult struct {
	Changed  bool
	Revision int64
	State    string
}

// Snapshot is the shared compact live match payload pushed over SSE and
// Valkey. Match is null when the post-commit snapshot could not be built and
// clients should refetch once.
type Snapshot struct {
	MatchID  uuid.UUID     `json:"match_id"`
	State    string        `json:"state"`
	Revision int64         `json:"revision"`
	Match    *CompactMatch `json:"match"`
}

// CompactMatch is the viewer-independent live subset of a match detail.
type CompactMatch struct {
	Score          *Score               `json:"score"`
	SubmittedBy    *uuid.UUID           `json:"submitted_by"`
	SubmittedAt    *time.Time           `json:"submitted_at"`
	Participants   []CompactParticipant `json:"participants"`
	OpenSlots      []string             `json:"open_slots"`
	HasOpenDispute bool                 `json:"has_open_dispute"`
	Events         []CompactEvent       `json:"events"`
}

// CompactParticipant is a live participant without avatar or acceptance time.
type CompactParticipant struct {
	UserID uuid.UUID `json:"user_id"`
	Name   string    `json:"name"`
	Side   string    `json:"side"`
}

// CompactEvent is a live timeline event without payload data.
type CompactEvent struct {
	ID        uuid.UUID  `json:"id"`
	Type      string     `json:"type"`
	ActorID   *uuid.UUID `json:"actor_id"`
	CreatedAt time.Time  `json:"created_at"`
}

// StreamUpdate is one SSE-ready snapshot with shared serialized JSON so each
// API replica serializes a snapshot once for all local subscribers.
type StreamUpdate struct {
	State    string
	Revision int64
	JSON     []byte
}

// MatchStream is one accepted authenticated match subscription. Initial is
// sent before any Updates.
type MatchStream struct {
	Initial     StreamUpdate
	Updates     <-chan StreamUpdate
	Unsubscribe func()
}

// MatchPage is a cursor-paginated match list.
type MatchPage struct {
	Matches    []Match `json:"matches"`
	NextCursor *string `json:"next_cursor"`
}

// CreateInput is the create-match request body.
type CreateInput struct {
	Sport    string `json:"sport"`
	Format   string `json:"format"`
	BestOf   *int   `json:"best_of"`
	Friendly bool   `json:"friendly"`
}

// ListParams holds pagination and group-list filters.
type ListParams struct {
	Limit  int
	Cursor string
	Sport  string
	Format string
	State  string
	Player *uuid.UUID
}

// ResultInput is the submitted score. GamesPresent distinguishes an omitted
// games field from an empty or null one.
type ResultInput struct {
	Final        []int
	Games        [][]int
	GamesPresent bool
}

// ResultMatch is the compact match state returned after result actions.
type ResultMatch struct {
	ID    uuid.UUID `json:"id"`
	State string    `json:"state"`
}

// ResultPreview is the provisional rating preview. It is populated by the
// rating engine; until then responses carry null for this field.
type ResultPreview struct{}

// ResultResponse is returned by result submission and verification actions.
type ResultResponse struct {
	Match   ResultMatch    `json:"match"`
	Preview *ResultPreview `json:"preview"`
}

// DisputeInput is the optional body of a dispute action.
type DisputeInput struct {
	Reason string `json:"reason"`
}

// DisputeResponse is returned when opening a dispute flag.
type DisputeResponse struct {
	Match   ResultMatch `json:"match"`
	Dispute Dispute     `json:"dispute"`
}

// ResolveInput is the resolve endpoint body. Resolution is `valid` or
// `voided` (also accepting common aliases).
type ResolveInput struct {
	Resolution string `json:"resolution"`
}

// EditInput is the admin edit endpoint body. At least one of score or state
// must be set. Score uses the same shape as result submission.
type EditInput struct {
	Score *ResultInput
	State *string
}

// GroupContext is the group data matches needs: the group's name and settings.
type GroupContext struct {
	ID       uuid.UUID
	Name     string
	Settings groups.GroupSettings
}

// ListQuery is the store-level pagination and filter query.
type ListQuery struct {
	Limit      int
	CursorTime *time.Time
	CursorID   *uuid.UUID
	Sport      string
	Format     string
	State      string
	Player     *uuid.UUID
}

// JoinInput is the atomic join request passed to the store.
type JoinInput struct {
	MatchID    uuid.UUID
	UserID     uuid.UUID
	Side       string
	AcceptedAt time.Time
	EventID    uuid.UUID
}

// ResultTransition is the atomic result submission passed to the store.
type ResultTransition struct {
	MatchID        uuid.UUID
	UserID         uuid.UUID
	Score          Score
	SubmittedAt    time.Time
	EventID        uuid.UUID
	AutoValidateAt time.Time
	// NotificationRecipients receive the result-submitted in-app notification
	// in the same transaction as the transition.
	NotificationRecipients []uuid.UUID
}

// ConfirmTransition is the atomic confirmation passed to the store.
type ConfirmTransition struct {
	MatchID     uuid.UUID
	UserID      uuid.UUID
	ConfirmedAt time.Time
	EventID     uuid.UUID
	Friendly    bool
	// NotificationRecipients receive the result-confirmed in-app notification
	// in the same transaction as the transition.
	NotificationRecipients []uuid.UUID
}

// DisputeTransition is the atomic dispute flag creation passed to the store.
type DisputeTransition struct {
	MatchID   uuid.UUID
	UserID    uuid.UUID
	Reason    string
	CreatedAt time.Time
	EventID   uuid.UUID
	DisputeID uuid.UUID
	// NotificationRecipients are the eligible verifiers who receive the
	// dispute notification in the same transaction as the transition.
	NotificationRecipients []uuid.UUID
}

// ResolveTransition is the atomic admin dispute resolution passed to the store.
type ResolveTransition struct {
	MatchID    uuid.UUID
	ActorID    uuid.UUID
	Resolution string
	Now        time.Time
	EventID    uuid.UUID
	AuditID    uuid.UUID
	Friendly   bool
	// NotificationRecipients receive the result-confirmed or result-voided
	// in-app notification in the same transaction as the transition.
	NotificationRecipients []uuid.UUID
}

// EditTransition is the atomic admin score/state edit passed to the store.
type EditTransition struct {
	MatchID  uuid.UUID
	ActorID  uuid.UUID
	Score    *Score
	State    *string
	Now      time.Time
	EventID  uuid.UUID
	AuditID  uuid.UUID
	Friendly bool
	// NotificationRecipients receive the result-confirmed or result-voided
	// in-app notification when the edit finalizes the match.
	NotificationRecipients []uuid.UUID
}
