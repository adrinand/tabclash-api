// Package matches implements group match lobbies, share links, joining,
// result submission, confirmation, disputes, and admin resolution.
// Authorization decisions come from the shared policy service.
package matches

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

const (
	SportFoosball    = groups.SportFoosball
	SportTableTennis = groups.SportTableTennis

	FormatSingles = "singles"
	FormatDoubles = "doubles"

	StateOpen    = "open"
	StateExpired = "expired"
	StatePending = "pending"
	StateValid   = "valid"
	StateVoided  = "voided"

	SideA = "A"
	SideB = "B"

	DefaultListLimit = 20
	MaxListLimit     = 100

	// Global minimum durations measured from the latest lobby join.
	MinFoosballDuration    = 60 * time.Second
	MinTableTennisDuration = 120 * time.Second

	DefaultReminderAfter        = 6 * time.Hour
	DefaultExpiryAfter          = 72 * time.Hour
	DefaultAutoValidateAfter    = 24 * time.Hour
	DisputeStatusOpen           = "open"
	DisputeStatusResolved       = "resolved"
	DisputeResolutionVoided     = "voided"
	DisputeResolutionReinstated = "reinstated"
	DisputeResolutionEdited     = "edited"
)

// Score is a match result. Final is the points for best-of-1 matches, and the
// games won per side for longer series. Games holds per-game points only for
// best-of-N series with best_of > 1.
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

// Match is the list-item view of a group match. Detail adds share state,
// events, dispute state and an optional private head-to-head snippet.
type Match struct {
	ID             uuid.UUID     `json:"id"`
	GroupID        uuid.UUID     `json:"group_id"`
	CreatedBy      uuid.UUID     `json:"created_by"`
	SubmittedBy    *uuid.UUID    `json:"-"`
	Sport          string        `json:"sport"`
	Format         string        `json:"format"`
	State          string        `json:"state"`
	BestOf         int           `json:"best_of"`
	Score          *Score        `json:"score"`
	Friendly       bool          `json:"friendly"`
	ConfirmedBy    *uuid.UUID    `json:"confirmed_by,omitempty"`
	ConfirmedAt    *time.Time    `json:"confirmed_at,omitempty"`
	HasOpenDispute bool          `json:"has_open_dispute"`
	CreatedAt      time.Time     `json:"created_at"`
	SubmittedAt    *time.Time    `json:"submitted_at"`
	ValidAt        *time.Time    `json:"valid_at"`
	ShareToken     string        `json:"-"`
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

// Dispute is a review flag attached to a match. It never changes match state
// or ratings by itself.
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

// Share is a match's share link state.
type Share struct {
	Token string `json:"token"`
	URL   string `json:"url"`
}

// ShareResponse is returned by the share endpoint.
type ShareResponse struct {
	Token     string   `json:"token"`
	URL       string   `json:"url"`
	OpenSlots []string `json:"open_slots"`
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

// HeadToHeadSnippet is the signed-in participant's own-perspective rivalry
// summary for a match's group, sport and format. It is never included for
// group members who did not participate.
type HeadToHeadSnippet struct {
	GroupID   uuid.UUID         `json:"group_id"`
	Sport     string            `json:"sport"`
	Format    string            `json:"format"`
	Opponents []RivalryOpponent `json:"opponents"`
}

// MatchDetail is a match with its share link, event timeline, and optional
// private or dispute state.
type MatchDetail struct {
	Match
	Share       Share              `json:"share"`
	Events      []Event            `json:"events"`
	OpenDispute *Dispute           `json:"open_dispute"`
	HeadToHead  *HeadToHeadSnippet `json:"head_to_head,omitempty"`
}

// GroupPreview is the group shown on a public match preview.
type GroupPreview struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// PreviewParticipant is one participant on a public match preview.
type PreviewParticipant struct {
	UserID uuid.UUID `json:"user_id"`
	Name   string    `json:"name"`
	Avatar *string   `json:"avatar"`
	Side   string    `json:"side"`
}

// Preview is the public view of a shared match.
type Preview struct {
	Sport        string               `json:"sport"`
	Format       string               `json:"format"`
	BestOf       int                  `json:"best_of"`
	State        string               `json:"state"`
	Friendly     bool                 `json:"friendly"`
	Group        *GroupPreview        `json:"group"`
	Participants []PreviewParticipant `json:"participants"`
	OpenSlots    []string             `json:"open_slots"`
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

// ResolveInput is the resolve endpoint body. Resolution is `voided` or
// `reinstated` (also accepting `void`/`reinstate`).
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

// Update status values. An empty status is a normal lobby update; the score
// submission status is terminal and closes the stream.
const (
	UpdateStatusScoreSubmitted = "score_submitted"
)

// Update is a lightweight realtime signal published for a match. It carries
// only the match id, state, and optional terminal status; clients refetch the
// REST detail or preview.
type Update struct {
	MatchID uuid.UUID `json:"match_id"`
	State   string    `json:"state"`
	Status  string    `json:"status,omitempty"`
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
}

// ConfirmTransition is the atomic confirmation passed to the store.
type ConfirmTransition struct {
	MatchID     uuid.UUID
	UserID      uuid.UUID
	ConfirmedAt time.Time
	EventID     uuid.UUID
	Friendly    bool
}

// DisputeTransition is the atomic dispute flag creation passed to the store.
type DisputeTransition struct {
	MatchID   uuid.UUID
	UserID    uuid.UUID
	Reason    string
	CreatedAt time.Time
	EventID   uuid.UUID
	DisputeID uuid.UUID
}

// ResolveTransition is the atomic admin void/reinstate passed to the store.
type ResolveTransition struct {
	MatchID    uuid.UUID
	ActorID    uuid.UUID
	Resolution string
	Now        time.Time
	EventID    uuid.UUID
	AuditID    uuid.UUID
	Friendly   bool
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
}

// Store persists matches, participants, disputes, events, and transactional
// job enqueues.
type Store interface {
	GetGroupContext(ctx context.Context, groupID uuid.UUID) (GroupContext, error)
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
	CreateMatch(ctx context.Context, match Match, creator Participant, event Event) error
	GetMatch(ctx context.Context, matchID uuid.UUID) (Match, error)
	GetMatchByShareToken(ctx context.Context, shareToken string) (Match, error)
	ListParticipants(ctx context.Context, matchIDs []uuid.UUID) (map[uuid.UUID][]Participant, error)
	ListEvents(ctx context.Context, matchID uuid.UUID) ([]Event, error)
	ListDisputes(ctx context.Context, matchID uuid.UUID) ([]Dispute, error)
	ListGroupMatches(ctx context.Context, groupID uuid.UUID, query ListQuery) ([]Match, error)
	ListUserMatches(ctx context.Context, userID uuid.UUID, query ListQuery) ([]Match, error)
	RotateShareToken(ctx context.Context, matchID uuid.UUID, token string) (string, error)
	JoinMatch(ctx context.Context, input JoinInput) error
	MarkResultPending(ctx context.Context, input ResultTransition) error
	ConfirmResult(ctx context.Context, input ConfirmTransition) error
	CreateDispute(ctx context.Context, input DisputeTransition) (Dispute, error)
	ResolveMatch(ctx context.Context, input ResolveTransition) error
	EditMatch(ctx context.Context, input EditTransition) error
}

// HeadToHeadProvider supplies the signed-in participant's private match
// snippet. It is optional so match-only tests can construct the service
// without the engagement stack.
type HeadToHeadProvider interface {
	MatchHeadToHead(ctx context.Context, actorID, matchID uuid.UUID) (*HeadToHeadSnippet, error)
}

// PolicyService is the authorization behavior consumed by match services.
type PolicyService interface {
	CanCreateMatch(actorID, groupID uuid.UUID, membership *policy.Membership, creationPolicy policy.MatchCreationPolicy) policy.Decision
	CanViewGroup(actorID, groupID uuid.UUID, membership *policy.Membership) policy.Decision
	CanViewMatch(actorID uuid.UUID, match policy.Match, membership *policy.Membership) policy.Decision
	CanShareMatch(actorID uuid.UUID, match policy.Match, membership *policy.Membership) policy.Decision
	CanJoinSharedMatch(actor policy.Actor, match policy.Match, membership *policy.Membership) policy.Decision
	CanSubmitResult(actorID uuid.UUID, match policy.Match) policy.Decision
	CanConfirmResult(actorID uuid.UUID, match policy.Match) policy.Decision
	CanDisputeResult(actorID uuid.UUID, match policy.Match) policy.Decision
	CanResolveMatch(actor policy.Actor, match policy.Match, membership *policy.Membership) policy.Decision
	CanEditMatch(actor policy.Actor, match policy.Match, membership *policy.Membership) policy.Decision
}

// GroupRules is the group-settings behavior consumed by match creation.
type GroupRules interface {
	NormalizeSettings(settings groups.GroupSettings) groups.GroupSettings
	ValidateBestOf(sport string, value int) error
}
