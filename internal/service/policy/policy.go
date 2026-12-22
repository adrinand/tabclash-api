// Package policy implements Tabclash's authorization policy as a service.
//
// Other services resolve the actor and the relevant memberships, matches, and
// relationships, then call PolicyService. Predicates return a Decision with a
// domain denial reason; calling services map reasons to shared service errors
// without leaking groups, matches, profiles, or platform routes.
package policy

import (
	"time"

	"github.com/google/uuid"
)

// CountedResultDisputeWindow is how long opposing players may dispute a match
// after it became valid.
const CountedResultDisputeWindow = 7 * 24 * time.Hour

// DenyReason identifies why a Decision denied access.
type DenyReason uint8

const (
	// DenyUnauthenticated means there is no authenticated actor.
	DenyUnauthenticated DenyReason = iota + 1
	// DenyNotFound means the resource must appear absent: non-members of a
	// group, outsiders to a match or profile, or non-platform-owners on
	// platform actions.
	DenyNotFound
	// DenyForbidden means the actor may see the resource but may not perform
	// this action.
	DenyForbidden
)

// Decision is the result of a policy check. The zero value denies access.
type Decision struct {
	allowed bool
	reason  DenyReason
}

// Allow returns an allowing decision.
func Allow() Decision { return Decision{allowed: true} }

// Deny returns a denying decision with the given reason.
func Deny(reason DenyReason) Decision { return Decision{reason: reason} }

// Allowed reports whether the action is permitted.
func (d Decision) Allowed() bool { return d.allowed }

// Reason returns why access was denied. It is zero when Allowed is true.
func (d Decision) Reason() DenyReason { return d.reason }

// PolicyService is the authorization policy service injected into other services.
type PolicyService struct{}

// NewPolicyService constructs the stateless authorization policy service.
func NewPolicyService() *PolicyService { return &PolicyService{} }

// Actor is the authenticated user performing an action.
type Actor struct {
	UserID          uuid.UUID
	IsPlatformAdmin bool
}

func (a Actor) authenticated() bool { return a.UserID != uuid.Nil }

// Role is a membership role within a group.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

func (r Role) valid() bool {
	return r == RoleOwner || r == RoleAdmin || r == RoleMember
}

func (r Role) canManageGroup() bool {
	return r == RoleOwner || r == RoleAdmin
}

// Membership is a user's role in a group.
type Membership struct {
	UserID  uuid.UUID
	GroupID uuid.UUID
	Role    Role
}

func (m Membership) validFor(actorID uuid.UUID) bool {
	return actorID != uuid.Nil &&
		m.UserID == actorID &&
		m.GroupID != uuid.Nil &&
		m.Role.valid()
}

func (m Membership) belongsTo(actorID, groupID uuid.UUID) bool {
	return groupID != uuid.Nil && m.validFor(actorID) && m.GroupID == groupID
}

// Side is a participant's side in a match.
type Side string

const (
	SideA Side = "A"
	SideB Side = "B"
)

func (s Side) valid() bool { return s == SideA || s == SideB }

// MatchState is the lifecycle state of a match.
type MatchState string

const (
	MatchStateOpen     MatchState = "open"
	MatchStateExpired  MatchState = "expired"
	MatchStatePending  MatchState = "pending"
	MatchStateValid    MatchState = "valid"
	MatchStateDisputed MatchState = "disputed"
	MatchStateVoided   MatchState = "voided"
)

// GeneralBoardStatus is a player's general leaderboard visibility state.
type GeneralBoardStatus string

const (
	GeneralBoardEligible GeneralBoardStatus = "eligible"
	GeneralBoardHidden   GeneralBoardStatus = "hidden"
	GeneralBoardBanned   GeneralBoardStatus = "banned"
)

// Participant is a player in a match.
type Participant struct {
	UserID uuid.UUID
	Side   Side
}

// Match is the authorization-relevant view of a match.
type Match struct {
	ID           uuid.UUID
	GroupID      *uuid.UUID // nil for a general match with no owning group
	SubmittedBy  *uuid.UUID
	State        MatchState
	Participants []Participant
	ValidAt      *time.Time
}

// MatchCreationPolicy controls who in a group may create matches.
type MatchCreationPolicy string

const (
	// MatchCreationMembers allows any group member to create a match.
	MatchCreationMembers MatchCreationPolicy = "members"
	// MatchCreationAdmins restricts creation to the group's owner and admins.
	MatchCreationAdmins MatchCreationPolicy = "admins"
)

// InvitePolicy controls who can see and share a group's invite link. Managing
// the link (regenerating, re-enabling, disabling) stays owner/admin-only.
type InvitePolicy string

const (
	// InvitePolicyAdmins allows only the owner and admins to see the link.
	InvitePolicyAdmins InvitePolicy = "admins"
	// InvitePolicyMembers allows every group member to see the link.
	InvitePolicyMembers InvitePolicy = "members"
)

// MembershipFor finds an actor's valid membership in a group.
func MembershipFor(memberships []Membership, userID, groupID uuid.UUID) (Membership, bool) {
	if userID == uuid.Nil || groupID == uuid.Nil {
		return Membership{}, false
	}
	for _, membership := range memberships {
		if membership.belongsTo(userID, groupID) {
			return membership, true
		}
	}
	return Membership{}, false
}

// IsGroupMember reports whether the user has a valid membership in the group.
func IsGroupMember(memberships []Membership, userID, groupID uuid.UUID) bool {
	_, ok := MembershipFor(memberships, userID, groupID)
	return ok
}

// ParticipantFor finds a user's participant row in a match.
func ParticipantFor(match Match, userID uuid.UUID) (Participant, bool) {
	if userID == uuid.Nil {
		return Participant{}, false
	}
	for _, participant := range match.Participants {
		if participant.UserID == userID {
			return participant, true
		}
	}
	return Participant{}, false
}

// IsParticipant reports whether the user is a participant in the match.
func IsParticipant(match Match, userID uuid.UUID) bool {
	_, ok := ParticipantFor(match, userID)
	return ok
}

// SharedGroup reports whether both users are members of at least one common group.
func SharedGroup(userA, userB uuid.UUID, memberships []Membership) bool {
	if userA == uuid.Nil || userB == uuid.Nil {
		return false
	}
	groups := make(map[uuid.UUID]struct{})
	for _, membership := range memberships {
		if membership.validFor(userA) {
			groups[membership.GroupID] = struct{}{}
		}
	}
	for _, membership := range memberships {
		if membership.validFor(userB) {
			if _, ok := groups[membership.GroupID]; ok {
				return true
			}
		}
	}
	return false
}

// CoPlayer reports whether both users participated in at least one common match.
func CoPlayer(userA, userB uuid.UUID, matches []Match) bool {
	if userA == uuid.Nil || userB == uuid.Nil {
		return false
	}
	for _, match := range matches {
		if IsParticipant(match, userA) && IsParticipant(match, userB) {
			return true
		}
	}
	return false
}

// Relationship describes how two users are related for profile visibility.
type Relationship struct {
	Self        bool
	SharedGroup bool
	CoPlayer    bool
}

// RelationshipBetween resolves the relationship between the actor and target user.
func RelationshipBetween(actorID, targetID uuid.UUID, memberships []Membership, matches []Match) Relationship {
	return Relationship{
		Self:        actorID != uuid.Nil && actorID == targetID,
		SharedGroup: SharedGroup(actorID, targetID, memberships),
		CoPlayer:    CoPlayer(actorID, targetID, matches),
	}
}

func opposingPlayer(actorID uuid.UUID, match Match) bool {
	if actorID == uuid.Nil || match.SubmittedBy == nil || *match.SubmittedBy == uuid.Nil {
		return false
	}
	submitter, ok := ParticipantFor(match, *match.SubmittedBy)
	if !ok || !submitter.Side.valid() {
		return false
	}
	actor, ok := ParticipantFor(match, actorID)
	if !ok || !actor.Side.valid() {
		return false
	}
	return actor.Side != submitter.Side
}

// CanCreateGroup allows any authenticated user to create a group.
func (p *PolicyService) CanCreateGroup(actor Actor) Decision {
	if !actor.authenticated() {
		return Deny(DenyUnauthenticated)
	}
	return Allow()
}

// CanViewGroup allows any member of the target group to view it.
func (p *PolicyService) CanViewGroup(actorID, groupID uuid.UUID, membership *Membership) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if membership == nil || !membership.belongsTo(actorID, groupID) {
		return Deny(DenyNotFound)
	}
	return Allow()
}

// CanCreateMatch allows a group member to create a match, optionally
// restricted by the group's match creation policy to the owner and admins.
func (p *PolicyService) CanCreateMatch(actorID, groupID uuid.UUID, membership *Membership, creationPolicy MatchCreationPolicy) Decision {
	if decision := p.CanViewGroup(actorID, groupID, membership); !decision.Allowed() {
		return decision
	}
	switch creationPolicy {
	case "", MatchCreationMembers:
		return Allow()
	case MatchCreationAdmins:
		if membership.Role.canManageGroup() {
			return Allow()
		}
		return Deny(DenyForbidden)
	default:
		return Deny(DenyForbidden)
	}
}

// CanCreateGeneralMatch allows any authenticated user to create a general
// match with no owning group.
func (p *PolicyService) CanCreateGeneralMatch(actor Actor) Decision {
	if !actor.authenticated() {
		return Deny(DenyUnauthenticated)
	}
	return Allow()
}

// CanViewMatch allows a participant or a member of the match's group to view it.
func (p *PolicyService) CanViewMatch(actorID uuid.UUID, match Match, membership *Membership) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if IsParticipant(match, actorID) {
		return Allow()
	}
	if match.GroupID != nil && membership != nil && membership.belongsTo(actorID, *match.GroupID) {
		return Allow()
	}
	return Deny(DenyNotFound)
}

// CanShareMatch allows a group member or a participant to share the match link.
func (p *PolicyService) CanShareMatch(actorID uuid.UUID, match Match, membership *Membership) Decision {
	return p.CanViewMatch(actorID, match, membership)
}

// CanJoinSharedMatch allows any authenticated user to claim an open slot on a
// general match. A group match accepts only current members of its group;
// non-members are forbidden. Slot availability and state are separate checks.
func (p *PolicyService) CanJoinSharedMatch(actor Actor, match Match, membership *Membership) Decision {
	if !actor.authenticated() {
		return Deny(DenyUnauthenticated)
	}
	if match.GroupID == nil {
		return Allow()
	}
	if membership != nil && membership.belongsTo(actor.UserID, *match.GroupID) {
		return Allow()
	}
	return Deny(DenyForbidden)
}

// CanSubmitResult allows any participant to submit a result. The verification
// state machine (#24) enforces that the match is open and the roster is full.
func (p *PolicyService) CanSubmitResult(actorID uuid.UUID, match Match) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if !IsParticipant(match, actorID) {
		return Deny(DenyNotFound)
	}
	return Allow()
}

// CanConfirmResult allows an opposing player of the submitter to confirm. The
// verification state machine (#24) enforces that the match is pending.
func (p *PolicyService) CanConfirmResult(actorID uuid.UUID, match Match) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if !IsParticipant(match, actorID) {
		return Deny(DenyNotFound)
	}
	if !opposingPlayer(actorID, match) {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanDisputeResult allows an opposing player to dispute a pending result or a
// valid result within the 7-day counted-result window.
func (p *PolicyService) CanDisputeResult(actorID uuid.UUID, match Match, now time.Time) Decision {
	if decision := p.CanConfirmResult(actorID, match); !decision.Allowed() {
		return decision
	}
	if now.IsZero() {
		return Deny(DenyForbidden)
	}
	switch match.State {
	case MatchStatePending:
		return Allow()
	case MatchStateValid:
		if match.ValidAt == nil || now.After(match.ValidAt.Add(CountedResultDisputeWindow)) {
			return Deny(DenyForbidden)
		}
		return Allow()
	default:
		return Deny(DenyForbidden)
	}
}

// CanResolveGroupMatch allows an admin or owner of the match's owning group to
// resolve, void, reinstate, or edit a group match.
func (p *PolicyService) CanResolveGroupMatch(actor Actor, match Match, membership *Membership) Decision {
	if !actor.authenticated() {
		return Deny(DenyUnauthenticated)
	}
	if match.GroupID == nil {
		return Deny(DenyNotFound)
	}
	if membership == nil || !membership.belongsTo(actor.UserID, *match.GroupID) {
		return Deny(DenyNotFound)
	}
	if !membership.Role.canManageGroup() {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanResolveGeneralMatch allows a platform owner to resolve a general match.
// Non-platform-owners get 404, like other platform-only actions.
func (p *PolicyService) CanResolveGeneralMatch(actor Actor, match Match) Decision {
	if !actor.authenticated() {
		return Deny(DenyUnauthenticated)
	}
	if match.GroupID != nil {
		return Deny(DenyNotFound)
	}
	if !actor.IsPlatformAdmin {
		return Deny(DenyNotFound)
	}
	return Allow()
}

// CanResolveMatch allows a group admin/owner to resolve a group match, or a
// platform owner to resolve a general match.
func (p *PolicyService) CanResolveMatch(actor Actor, match Match, membership *Membership) Decision {
	if match.GroupID != nil {
		return p.CanResolveGroupMatch(actor, match, membership)
	}
	return p.CanResolveGeneralMatch(actor, match)
}

// CanEditMatch allows an admin/owner (group match) or platform owner
// (general match) to edit scores and state. Participants never change.
func (p *PolicyService) CanEditMatch(actor Actor, match Match, membership *Membership) Decision {
	return p.CanResolveMatch(actor, match, membership)
}

// CanPerformPlatformAction allows platform owners and returns 404 to everyone
// else so platform routes do not reveal their existence.
func (p *PolicyService) CanPerformPlatformAction(actor Actor) Decision {
	if !actor.authenticated() {
		return Deny(DenyUnauthenticated)
	}
	if !actor.IsPlatformAdmin {
		return Deny(DenyNotFound)
	}
	return Allow()
}

// CanExcludeMatchFromGeneral allows a platform owner to exclude a match from
// general ratings.
func (p *PolicyService) CanExcludeMatchFromGeneral(actor Actor) Decision {
	return p.CanPerformPlatformAction(actor)
}

// CanSetGeneralBoardStatus allows a platform owner to hide or ban a player from
// the general board.
func (p *PolicyService) CanSetGeneralBoardStatus(actor Actor) Decision {
	return p.CanPerformPlatformAction(actor)
}

// CanReviewFraudFlags allows a platform owner to review fraud flags.
func (p *PolicyService) CanReviewFraudFlags(actor Actor) Decision {
	return p.CanPerformPlatformAction(actor)
}

// CanManageGroup allows an admin or owner to manage settings, invites, and the
// Slack connection.
func (p *PolicyService) CanManageGroup(actorID, groupID uuid.UUID, membership *Membership) Decision {
	if decision := p.CanViewGroup(actorID, groupID, membership); !decision.Allowed() {
		return decision
	}
	if !membership.Role.canManageGroup() {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanManageMember allows an admin or owner to remove another non-owner member
// of the same group. Managing the owner is forbidden; ownership only changes
// through CanTransferOwnership.
func (p *PolicyService) CanManageMember(actorID, groupID uuid.UUID, membership, target *Membership) Decision {
	if decision := p.CanManageGroup(actorID, groupID, membership); !decision.Allowed() {
		return decision
	}
	if target == nil || target.UserID == uuid.Nil || target.GroupID != groupID || !target.Role.valid() {
		return Deny(DenyNotFound)
	}
	if target.Role == RoleOwner {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanViewInvite allows the owner and admins to see the group's invite link, and
// any member when the group's invite policy is members. Managing the link stays
// restricted to CanManageGroup.
func (p *PolicyService) CanViewInvite(actorID, groupID uuid.UUID, membership *Membership, invitePolicy InvitePolicy) Decision {
	if decision := p.CanViewGroup(actorID, groupID, membership); !decision.Allowed() {
		return decision
	}
	if membership.Role.canManageGroup() || invitePolicy == InvitePolicyMembers {
		return Allow()
	}
	return Deny(DenyForbidden)
}

// CanLeaveGroup allows a member or admin to remove their own membership. The
// owner cannot leave; ownership must be transferred first.
func (p *PolicyService) CanLeaveGroup(actorID, groupID uuid.UUID, membership *Membership) Decision {
	if decision := p.CanViewGroup(actorID, groupID, membership); !decision.Allowed() {
		return decision
	}
	if membership.Role == RoleOwner {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanChangeMemberRole allows an admin or owner to promote or demote a
// non-owner member between admin and member. Assigning owner is forbidden.
func (p *PolicyService) CanChangeMemberRole(actorID, groupID uuid.UUID, membership, target *Membership, newRole Role) Decision {
	if decision := p.CanManageMember(actorID, groupID, membership, target); !decision.Allowed() {
		return decision
	}
	switch newRole {
	case RoleAdmin, RoleMember:
		return Allow()
	default:
		return Deny(DenyForbidden)
	}
}

// CanDeleteGroup allows only the group owner to delete the group.
func (p *PolicyService) CanDeleteGroup(actorID, groupID uuid.UUID, membership *Membership) Decision {
	if decision := p.CanViewGroup(actorID, groupID, membership); !decision.Allowed() {
		return decision
	}
	if membership.Role != RoleOwner {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanTransferOwnership allows an owner to transfer ownership to an existing
// admin of the same group.
func (p *PolicyService) CanTransferOwnership(actorID, groupID uuid.UUID, membership, target *Membership) Decision {
	if decision := p.CanDeleteGroup(actorID, groupID, membership); !decision.Allowed() {
		return decision
	}
	if target == nil ||
		target.UserID == uuid.Nil ||
		target.UserID == actorID ||
		target.GroupID != groupID ||
		target.Role != RoleAdmin {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanViewProfile allows the player, members of a shared group, or co-players in
// any match to view the profile. Outsiders get 404. Use
// CanViewProfileGroupStats before exposing per-group data to co-players who do
// not share a group.
func (p *PolicyService) CanViewProfile(actorID, targetID uuid.UUID, memberships []Membership, matches []Match) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if targetID == uuid.Nil {
		return Deny(DenyNotFound)
	}
	relationship := RelationshipBetween(actorID, targetID, memberships, matches)
	if relationship.Self || relationship.SharedGroup || relationship.CoPlayer {
		return Allow()
	}
	return Deny(DenyNotFound)
}

// CanViewProfileGroupStats allows the player or a member of a shared group to
// view per-group profile stats. Co-player-only relationships get 404 because
// co-players may see only name, avatar, head-to-head, and a placed rating.
func (p *PolicyService) CanViewProfileGroupStats(actorID, targetID uuid.UUID, memberships []Membership) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if targetID == uuid.Nil {
		return Deny(DenyNotFound)
	}
	if actorID == targetID || SharedGroup(actorID, targetID, memberships) {
		return Allow()
	}
	return Deny(DenyNotFound)
}

// CanSeeGeneralRating allows the player or a co-player to see the general rating
// number once placement is complete, provided the target is not hidden or
// banned from the general board. Outsiders get 404; hidden/banned or incomplete
// placement returns 403.
func (p *PolicyService) CanSeeGeneralRating(actorID, targetID uuid.UUID, placementComplete bool, status GeneralBoardStatus, memberships []Membership, matches []Match) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if targetID == uuid.Nil {
		return Deny(DenyNotFound)
	}
	relationship := RelationshipBetween(actorID, targetID, memberships, matches)
	if !relationship.Self && !relationship.CoPlayer {
		return Deny(DenyNotFound)
	}
	if status != GeneralBoardEligible {
		return Deny(DenyForbidden)
	}
	if !placementComplete {
		return Deny(DenyForbidden)
	}
	return Allow()
}

// CanAppearOnGeneralLeaderboard reports whether a player satisfies the opt-in,
// placement, and general-board visibility gates.
func (p *PolicyService) CanAppearOnGeneralLeaderboard(optIn, placementComplete bool, status GeneralBoardStatus) bool {
	return optIn && placementComplete && status == GeneralBoardEligible
}

// CanDeleteOwnAccount allows a user to delete only their own account. Fresh
// re-authentication and confirmation are enforced by the account deletion flow.
func (p *PolicyService) CanDeleteOwnAccount(actorID, targetID uuid.UUID) Decision {
	if actorID == uuid.Nil {
		return Deny(DenyUnauthenticated)
	}
	if targetID == uuid.Nil || targetID != actorID {
		return Deny(DenyForbidden)
	}
	return Allow()
}
