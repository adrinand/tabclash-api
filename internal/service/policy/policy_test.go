package policy

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	userA   = uuid.MustParse("01900000-0000-7000-8000-000000000001")
	userB   = uuid.MustParse("01900000-0000-7000-8000-000000000002")
	userC   = uuid.MustParse("01900000-0000-7000-8000-000000000003")
	userD   = uuid.MustParse("01900000-0000-7000-8000-000000000004")
	userE   = uuid.MustParse("01900000-0000-7000-8000-000000000005")
	groupA  = uuid.MustParse("01900000-0000-7000-8000-000000000101")
	groupB  = uuid.MustParse("01900000-0000-7000-8000-000000000102")
	matchID = uuid.MustParse("01900000-0000-7000-8000-000000000201")
	otherID = uuid.MustParse("01900000-0000-7000-8000-000000000202")
)

func membershipFor(userID, groupID uuid.UUID, role Role) *Membership {
	return &Membership{UserID: userID, GroupID: groupID, Role: role}
}

func idPtr(id uuid.UUID) *uuid.UUID { return &id }

func timePtr(t time.Time) *time.Time { return &t }

func assertDecision(t *testing.T, got Decision, wantAllowed bool, wantReason DenyReason) {
	t.Helper()
	if got.Allowed() != wantAllowed {
		t.Fatalf("Allowed() = %v, want %v (reason %v)", got.Allowed(), wantAllowed, got.Reason())
	}
	if !wantAllowed && got.Reason() != wantReason {
		t.Fatalf("Reason() = %v, want %v", got.Reason(), wantReason)
	}
}

var testPolicy = NewPolicyService()

func TestDecisionZeroValueDenies(t *testing.T) {
	if (Decision{}).Allowed() {
		t.Error("zero Decision must deny access")
	}
	if got := (Decision{}).Reason(); got != 0 {
		t.Errorf("zero Decision Reason() = %v, want zero", got)
	}
	if !Allow().Allowed() || Deny(DenyNotFound).Allowed() {
		t.Error("Allow/Deny constructors returned wrong allowed state")
	}
	if got := Deny(DenyForbidden).Reason(); got != DenyForbidden {
		t.Errorf("DenyReason = %v, want DenyForbidden", got)
	}
}

func TestGroupMembershipAndResolutionHelpers(t *testing.T) {
	memberships := []Membership{
		{UserID: userA, GroupID: groupA, Role: RoleMember},
		{UserID: userB, GroupID: groupA, Role: RoleAdmin},
		{UserID: userC, GroupID: groupB, Role: RoleOwner},
		{UserID: userD, GroupID: uuid.Nil, Role: RoleOwner}, // invalid group
		{UserID: userD, GroupID: groupB, Role: Role("unknown")},
	}

	found, ok := MembershipFor(memberships, userA, groupA)
	if !ok || found.Role != RoleMember {
		t.Fatalf("MembershipFor() = %+v, %v; want member membership", found, ok)
	}
	if _, ok := MembershipFor(memberships, userA, groupB); ok {
		t.Error("MembershipFor() found membership in wrong group")
	}
	if _, ok := MembershipFor(memberships, userA, uuid.Nil); ok {
		t.Error("MembershipFor() accepted nil group")
	}
	if _, ok := MembershipFor(memberships, uuid.Nil, groupA); ok {
		t.Error("MembershipFor() accepted nil user")
	}
	if !IsGroupMember(memberships, userB, groupA) {
		t.Error("IsGroupMember() = false for valid membership")
	}
	if IsGroupMember(memberships, userD, groupB) {
		t.Error("IsGroupMember() accepted invalid role")
	}
	if !SharedGroup(userA, userB, memberships) {
		t.Error("SharedGroup() = false for members of the same group")
	}
	if SharedGroup(userA, userC, memberships) {
		t.Error("SharedGroup() = true for members of different groups")
	}
	if SharedGroup(userA, userE, memberships) {
		t.Error("SharedGroup() = true for user without membership")
	}
	if SharedGroup(uuid.Nil, userA, memberships) {
		t.Error("SharedGroup() = true for nil user")
	}

	match := Match{
		ID: matchID,
		Participants: []Participant{
			{UserID: userA, Side: SideA},
			{UserID: userB, Side: SideB},
		},
	}
	participant, ok := ParticipantFor(match, userB)
	if !ok || participant.Side != SideB {
		t.Fatalf("ParticipantFor() = %+v, %v; want side B", participant, ok)
	}
	if _, ok := ParticipantFor(match, userC); ok {
		t.Error("ParticipantFor() found non-participant")
	}
	if _, ok := ParticipantFor(match, uuid.Nil); ok {
		t.Error("ParticipantFor() accepted nil user")
	}
	if !IsParticipant(match, userA) {
		t.Error("IsParticipant() = false for participant")
	}
	if IsParticipant(match, userC) {
		t.Error("IsParticipant() = true for non-participant")
	}

	otherMatch := Match{
		ID:           otherID,
		Participants: []Participant{{UserID: userA, Side: SideA}, {UserID: userC, Side: SideB}},
	}
	if !CoPlayer(userA, userC, []Match{match, otherMatch}) {
		t.Error("CoPlayer() = false for users sharing a match")
	}
	if CoPlayer(userB, userC, []Match{match, otherMatch}) {
		t.Error("CoPlayer() = true for users not sharing a match")
	}
	if CoPlayer(uuid.Nil, userA, []Match{match}) {
		t.Error("CoPlayer() = true for nil user")
	}

	relationship := RelationshipBetween(userA, userB, memberships, []Match{otherMatch})
	if relationship.Self || !relationship.SharedGroup || relationship.CoPlayer {
		t.Errorf("RelationshipBetween(A, B) = %+v; want shared group only", relationship)
	}
	relationship = RelationshipBetween(userA, userC, memberships, []Match{match, otherMatch})
	if relationship.Self || relationship.SharedGroup || !relationship.CoPlayer {
		t.Errorf("RelationshipBetween(A, C) = %+v; want co-player only", relationship)
	}
	relationship = RelationshipBetween(userA, userA, memberships, nil)
	if !relationship.Self {
		t.Errorf("RelationshipBetween(A, A) = %+v; want self", relationship)
	}
}

func TestViewGroupAndCreateMatch(t *testing.T) {
	member := membershipFor(userA, groupA, RoleMember)

	assertDecision(t, testPolicy.CanViewGroup(userA, groupA, member), true, 0)
	assertDecision(t, testPolicy.CanViewGroup(userA, groupA, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewGroup(userA, groupA, membershipFor(userB, groupA, RoleMember)), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewGroup(userA, groupA, membershipFor(userA, groupB, RoleOwner)), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewGroup(userA, groupA, membershipFor(userA, uuid.Nil, RoleMember)), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewGroup(userA, groupA, membershipFor(userA, groupA, Role(""))), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewGroup(userA, uuid.Nil, member), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewGroup(uuid.Nil, groupA, member), false, DenyUnauthenticated)

	assertDecision(t, testPolicy.CanCreateGroup(Actor{UserID: userA}), true, 0)
	assertDecision(t, testPolicy.CanCreateGroup(Actor{}), false, DenyUnauthenticated)

	// Create match: any member by default; only the owner/admin when the group
	// restricts creation to admins.
	admin := membershipFor(userA, groupA, RoleAdmin)
	assertDecision(t, testPolicy.CanCreateMatch(userA, groupA, member, MatchCreationMembers), true, 0)
	assertDecision(t, testPolicy.CanCreateMatch(userA, groupA, member, ""), true, 0)
	assertDecision(t, testPolicy.CanCreateMatch(userA, groupA, member, MatchCreationAdmins), false, DenyForbidden)
	assertDecision(t, testPolicy.CanCreateMatch(userA, groupA, admin, MatchCreationAdmins), true, 0)
	assertDecision(t, testPolicy.CanCreateMatch(userA, groupA, member, MatchCreationPolicy("unknown")), false, DenyForbidden)
	assertDecision(t, testPolicy.CanCreateMatch(userD, groupA, member, MatchCreationMembers), false, DenyNotFound)
	assertDecision(t, testPolicy.CanCreateMatch(userA, groupB, membershipFor(userA, groupA, RoleOwner), MatchCreationMembers), false, DenyNotFound)
	assertDecision(t, testPolicy.CanCreateMatch(uuid.Nil, groupA, member, MatchCreationMembers), false, DenyUnauthenticated)

	// General match creation: any authenticated user.
	assertDecision(t, testPolicy.CanCreateGeneralMatch(Actor{UserID: userA}), true, 0)
	assertDecision(t, testPolicy.CanCreateGeneralMatch(Actor{}), false, DenyUnauthenticated)
}

func TestMatchAccessShareAndJoin(t *testing.T) {
	groupID := groupA
	match := Match{
		ID:      matchID,
		GroupID: &groupID,
		Participants: []Participant{
			{UserID: userA, Side: SideA},
			{UserID: userC, Side: SideB},
		},
	}
	memberOfGroup := membershipFor(userD, groupA, RoleMember)
	outsiderGroup := membershipFor(userE, groupB, RoleMember)

	// View match and share link: participant or member of the match's group.
	assertDecision(t, testPolicy.CanViewMatch(userA, match, nil), true, 0)
	assertDecision(t, testPolicy.CanViewMatch(userC, match, nil), true, 0)
	assertDecision(t, testPolicy.CanViewMatch(userD, match, memberOfGroup), true, 0)
	assertDecision(t, testPolicy.CanShareMatch(userA, match, nil), true, 0)
	assertDecision(t, testPolicy.CanShareMatch(userC, match, nil), true, 0)
	assertDecision(t, testPolicy.CanShareMatch(userD, match, memberOfGroup), true, 0)
	assertDecision(t, testPolicy.CanShareMatch(userE, match, outsiderGroup), false, DenyNotFound)
	assertDecision(t, testPolicy.CanShareMatch(userE, match, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewMatch(uuid.Nil, match, memberOfGroup), false, DenyUnauthenticated)

	// General match has no owning group, so only participants can view/share.
	generalMatch := match
	generalMatch.GroupID = nil
	assertDecision(t, testPolicy.CanViewMatch(userA, generalMatch, nil), true, 0)
	assertDecision(t, testPolicy.CanViewMatch(userD, generalMatch, memberOfGroup), false, DenyNotFound)
	assertDecision(t, testPolicy.CanShareMatch(userD, generalMatch, memberOfGroup), false, DenyNotFound)

	// Any authenticated user can join a general match; group matches accept
	// only current members of the group.
	assertDecision(t, testPolicy.CanJoinSharedMatch(Actor{UserID: userE}, generalMatch, nil), true, 0)
	assertDecision(t, testPolicy.CanJoinSharedMatch(Actor{}, generalMatch, nil), false, DenyUnauthenticated)
	assertDecision(t, testPolicy.CanJoinSharedMatch(Actor{UserID: userD}, match, memberOfGroup), true, 0)
	assertDecision(t, testPolicy.CanJoinSharedMatch(Actor{UserID: userE}, match, nil), false, DenyForbidden)
	assertDecision(t, testPolicy.CanJoinSharedMatch(Actor{UserID: userE}, match, outsiderGroup), false, DenyForbidden)
	assertDecision(t, testPolicy.CanJoinSharedMatch(Actor{}, match, memberOfGroup), false, DenyUnauthenticated)

	// Submit result: participants only.
	assertDecision(t, testPolicy.CanSubmitResult(userA, match), true, 0)
	assertDecision(t, testPolicy.CanSubmitResult(userC, match), true, 0)
	assertDecision(t, testPolicy.CanSubmitResult(userD, match), false, DenyNotFound)
	assertDecision(t, testPolicy.CanSubmitResult(userE, match), false, DenyNotFound)
	assertDecision(t, testPolicy.CanSubmitResult(uuid.Nil, match), false, DenyUnauthenticated)
}

func TestConfirmAndDisputeResult(t *testing.T) {
	submittedBy := userA
	match := Match{
		ID:          matchID,
		GroupID:     idPtr(groupA),
		SubmittedBy: &submittedBy,
		State:       MatchStatePending,
		Participants: []Participant{
			{UserID: userA, Side: SideA}, // submitter
			{UserID: userD, Side: SideA}, // doubles teammate
			{UserID: userB, Side: SideB}, // opponent
			{UserID: userC, Side: SideB},
		},
	}

	// Confirm / dispute: any opposing player, but not the submitter, a
	// teammate, or a non-participant.
	assertDecision(t, testPolicy.CanConfirmResult(userB, match), true, 0)
	assertDecision(t, testPolicy.CanConfirmResult(userC, match), true, 0)
	assertDecision(t, testPolicy.CanConfirmResult(userA, match), false, DenyForbidden)
	assertDecision(t, testPolicy.CanConfirmResult(userD, match), false, DenyForbidden)
	assertDecision(t, testPolicy.CanConfirmResult(userE, match), false, DenyNotFound)
	assertDecision(t, testPolicy.CanConfirmResult(uuid.Nil, match), false, DenyUnauthenticated)

	missingSubmitter := match
	missingSubmitter.SubmittedBy = nil
	assertDecision(t, testPolicy.CanConfirmResult(userB, missingSubmitter), false, DenyForbidden)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	// Pending result: opposing player may dispute.
	assertDecision(t, testPolicy.CanDisputeResult(userB, match, now), true, 0)
	assertDecision(t, testPolicy.CanDisputeResult(userC, match, now), true, 0)
	assertDecision(t, testPolicy.CanDisputeResult(userA, match, now), false, DenyForbidden)
	assertDecision(t, testPolicy.CanDisputeResult(userE, match, now), false, DenyNotFound)

	// Counted result: opposing player may dispute within 7 days of valid_at.
	valid := match
	valid.State = MatchStateValid
	valid.ValidAt = timePtr(now.Add(-time.Hour))
	assertDecision(t, testPolicy.CanDisputeResult(userB, valid, now), true, 0)

	valid.ValidAt = timePtr(now.Add(-CountedResultDisputeWindow - time.Second))
	assertDecision(t, testPolicy.CanDisputeResult(userB, valid, now), false, DenyForbidden)

	valid.ValidAt = nil
	assertDecision(t, testPolicy.CanDisputeResult(userB, valid, now), false, DenyForbidden)
	assertDecision(t, testPolicy.CanDisputeResult(userB, match, time.Time{}), false, DenyForbidden)
	assertDecision(t, testPolicy.CanDisputeResult(userB, valid, time.Time{}), false, DenyForbidden)

	// Disputing in other states is not permitted by the policy.
	for _, state := range []MatchState{MatchStateOpen, MatchStateExpired, MatchStateDisputed, MatchStateVoided, ""} {
		other := match
		other.State = state
		assertDecision(t, testPolicy.CanDisputeResult(userB, other, now), false, DenyForbidden)
	}
}

func TestResolveAndEditMatch(t *testing.T) {
	groupID := groupA
	groupMatch := Match{
		ID:      matchID,
		GroupID: &groupID,
		Participants: []Participant{
			{UserID: userA, Side: SideA},
			{UserID: userB, Side: SideB},
		},
	}
	generalMatch := groupMatch
	generalMatch.GroupID = nil

	admin := membershipFor(userD, groupA, RoleAdmin)
	owner := membershipFor(userE, groupA, RoleOwner)
	member := membershipFor(userA, groupA, RoleMember)
	otherGroupAdmin := membershipFor(userD, groupB, RoleAdmin)
	platformOwner := Actor{UserID: userE, IsPlatformAdmin: true}

	// Group match: admin or owner of the match's group resolves/edits.
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: userD}, groupMatch, admin), true, 0)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: userE}, groupMatch, owner), true, 0)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: userA}, groupMatch, member), false, DenyForbidden)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: userD, IsPlatformAdmin: true}, groupMatch, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: userD}, groupMatch, otherGroupAdmin), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: userD}, groupMatch, membershipFor(userE, groupA, RoleAdmin)), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: userD}, generalMatch, admin), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{}, groupMatch, admin), false, DenyUnauthenticated)

	// General match: platform owner only. Non-platform-owner gets 404.
	assertDecision(t, testPolicy.CanResolveGeneralMatch(platformOwner, generalMatch), true, 0)
	assertDecision(t, testPolicy.CanResolveGeneralMatch(Actor{UserID: userA}, generalMatch), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGeneralMatch(Actor{UserID: userD}, generalMatch), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGeneralMatch(platformOwner, groupMatch), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGeneralMatch(Actor{}, generalMatch), false, DenyUnauthenticated)

	// Generic dispatch and edit use the same authorities.
	assertDecision(t, testPolicy.CanResolveMatch(Actor{UserID: userD}, groupMatch, admin), true, 0)
	assertDecision(t, testPolicy.CanResolveMatch(platformOwner, generalMatch, nil), true, 0)
	assertDecision(t, testPolicy.CanResolveMatch(Actor{UserID: userA}, generalMatch, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanEditMatch(Actor{UserID: userD}, groupMatch, admin), true, 0)
	assertDecision(t, testPolicy.CanEditMatch(platformOwner, generalMatch, nil), true, 0)
	assertDecision(t, testPolicy.CanEditMatch(Actor{UserID: userA}, groupMatch, member), false, DenyForbidden)
}

func TestPlatformActions(t *testing.T) {
	actions := []struct {
		name string
		fn   func(Actor) Decision
	}{
		{name: "exclude match from general", fn: testPolicy.CanExcludeMatchFromGeneral},
		{name: "hide or ban player from general", fn: testPolicy.CanSetGeneralBoardStatus},
		{name: "review fraud flags", fn: testPolicy.CanReviewFraudFlags},
		{name: "platform action", fn: testPolicy.CanPerformPlatformAction},
	}
	for _, action := range actions {
		t.Run(action.name, func(t *testing.T) {
			assertDecision(t, action.fn(Actor{UserID: userE, IsPlatformAdmin: true}), true, 0)
			assertDecision(t, action.fn(Actor{UserID: userA}), false, DenyNotFound)
			assertDecision(t, action.fn(Actor{}), false, DenyUnauthenticated)
		})
	}
}

func TestManageGroupAndOwnership(t *testing.T) {
	owner := membershipFor(userA, groupA, RoleOwner)
	admin := membershipFor(userB, groupA, RoleAdmin)
	member := membershipFor(userC, groupA, RoleMember)
	targetAdmin := membershipFor(userB, groupA, RoleAdmin)
	targetMember := membershipFor(userC, groupA, RoleMember)
	targetOtherGroupAdmin := membershipFor(userD, groupB, RoleAdmin)

	// Settings, invites, Slack connection: admin or owner only; non-members get
	// 404, including a member of a different group.
	assertDecision(t, testPolicy.CanManageGroup(userA, groupA, owner), true, 0)
	assertDecision(t, testPolicy.CanManageGroup(userB, groupA, admin), true, 0)
	assertDecision(t, testPolicy.CanManageGroup(userC, groupA, member), false, DenyForbidden)
	assertDecision(t, testPolicy.CanManageGroup(userD, groupA, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanManageGroup(userD, groupA, admin), false, DenyNotFound)
	assertDecision(t, testPolicy.CanManageGroup(userA, groupB, owner), false, DenyNotFound)
	assertDecision(t, testPolicy.CanManageGroup(uuid.Nil, groupA, owner), false, DenyUnauthenticated)

	// Remove members and promote/demote: admin/owner manages non-owner members
	// only; the owner cannot be managed or assigned through member updates.
	assertDecision(t, testPolicy.CanManageMember(userA, groupA, owner, targetAdmin), true, 0)
	assertDecision(t, testPolicy.CanManageMember(userB, groupA, admin, targetMember), true, 0)
	assertDecision(t, testPolicy.CanManageMember(userB, groupA, admin, owner), false, DenyForbidden)
	assertDecision(t, testPolicy.CanManageMember(userC, groupA, member, targetMember), false, DenyForbidden)
	assertDecision(t, testPolicy.CanManageMember(userD, groupA, nil, targetMember), false, DenyNotFound)
	assertDecision(t, testPolicy.CanManageMember(userB, groupA, admin, targetOtherGroupAdmin), false, DenyNotFound)
	assertDecision(t, testPolicy.CanManageMember(userB, groupA, admin, nil), false, DenyNotFound)
	// Leave group: any non-owner may remove themselves; the owner must transfer
	// ownership first.
	assertDecision(t, testPolicy.CanLeaveGroup(userB, groupA, admin), true, 0)
	assertDecision(t, testPolicy.CanLeaveGroup(userC, groupA, member), true, 0)
	assertDecision(t, testPolicy.CanLeaveGroup(userA, groupA, owner), false, DenyForbidden)
	assertDecision(t, testPolicy.CanLeaveGroup(userD, groupA, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanLeaveGroup(userD, groupA, member), false, DenyNotFound)
	assertDecision(t, testPolicy.CanLeaveGroup(userA, groupB, owner), false, DenyNotFound)
	assertDecision(t, testPolicy.CanLeaveGroup(uuid.Nil, groupA, nil), false, DenyUnauthenticated)
	// Invite visibility: owner/admin always; members only when the policy
	// allows all members to see the link.
	assertDecision(t, testPolicy.CanViewInvite(userA, groupA, owner, InvitePolicyAdmins), true, 0)
	assertDecision(t, testPolicy.CanViewInvite(userB, groupA, admin, InvitePolicyAdmins), true, 0)
	assertDecision(t, testPolicy.CanViewInvite(userC, groupA, member, InvitePolicyAdmins), false, DenyForbidden)
	assertDecision(t, testPolicy.CanViewInvite(userB, groupA, admin, InvitePolicyMembers), true, 0)
	assertDecision(t, testPolicy.CanViewInvite(userC, groupA, member, InvitePolicyMembers), true, 0)
	assertDecision(t, testPolicy.CanViewInvite(userD, groupA, nil, InvitePolicyMembers), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewInvite(userD, groupA, member, InvitePolicyMembers), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewInvite(uuid.Nil, groupA, owner, InvitePolicyMembers), false, DenyUnauthenticated)
	assertDecision(t, testPolicy.CanChangeMemberRole(userA, groupA, owner, targetMember, RoleAdmin), true, 0)
	assertDecision(t, testPolicy.CanChangeMemberRole(userB, groupA, admin, targetAdmin, RoleMember), true, 0)
	assertDecision(t, testPolicy.CanChangeMemberRole(userB, groupA, admin, targetMember, RoleOwner), false, DenyForbidden)
	assertDecision(t, testPolicy.CanChangeMemberRole(userB, groupA, admin, owner, RoleMember), false, DenyForbidden)
	assertDecision(t, testPolicy.CanChangeMemberRole(userC, groupA, member, targetMember, RoleAdmin), false, DenyForbidden)

	// Delete group: owner only.
	assertDecision(t, testPolicy.CanDeleteGroup(userA, groupA, owner), true, 0)
	assertDecision(t, testPolicy.CanDeleteGroup(userB, groupA, admin), false, DenyForbidden)
	assertDecision(t, testPolicy.CanDeleteGroup(userC, groupA, member), false, DenyForbidden)
	assertDecision(t, testPolicy.CanDeleteGroup(userD, groupA, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanDeleteGroup(userA, groupB, owner), false, DenyNotFound)
	assertDecision(t, testPolicy.CanDeleteGroup(uuid.Nil, groupA, owner), false, DenyUnauthenticated)

	// Transfer ownership: owner to an existing admin of the same group.
	assertDecision(t, testPolicy.CanTransferOwnership(userA, groupA, owner, targetAdmin), true, 0)
	assertDecision(t, testPolicy.CanTransferOwnership(userA, groupA, owner, targetMember), false, DenyForbidden)
	assertDecision(t, testPolicy.CanTransferOwnership(userA, groupA, owner, targetOtherGroupAdmin), false, DenyForbidden)
	assertDecision(t, testPolicy.CanTransferOwnership(userA, groupA, owner, nil), false, DenyForbidden)
	assertDecision(t, testPolicy.CanTransferOwnership(userA, groupA, owner, membershipFor(userA, groupA, RoleAdmin)), false, DenyForbidden)
	assertDecision(t, testPolicy.CanTransferOwnership(userA, groupA, owner, membershipFor(uuid.Nil, groupA, RoleAdmin)), false, DenyForbidden)
	assertDecision(t, testPolicy.CanTransferOwnership(userB, groupA, admin, targetAdmin), false, DenyForbidden)
	assertDecision(t, testPolicy.CanTransferOwnership(userD, groupA, nil, targetAdmin), false, DenyNotFound)
	assertDecision(t, testPolicy.CanTransferOwnership(userA, groupB, owner, targetAdmin), false, DenyNotFound)
}

func TestProfileAndGeneralRatingVisibility(t *testing.T) {
	memberships := []Membership{
		{UserID: userA, GroupID: groupA, Role: RoleMember},
		{UserID: userB, GroupID: groupA, Role: RoleMember},
		{UserID: userC, GroupID: groupB, Role: RoleMember},
	}
	matches := []Match{
		{
			ID: matchID,
			Participants: []Participant{
				{UserID: userA, Side: SideA},
				{UserID: userC, Side: SideB},
			},
		},
	}

	// View a profile: self, shared-group member, or co-player.
	assertDecision(t, testPolicy.CanViewProfile(userA, userA, memberships, matches), true, 0)
	assertDecision(t, testPolicy.CanViewProfile(userA, userB, memberships, matches), true, 0)
	assertDecision(t, testPolicy.CanViewProfile(userA, userC, memberships, matches), true, 0)
	assertDecision(t, testPolicy.CanViewProfile(userB, userC, memberships, matches), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewProfile(userA, userD, memberships, matches), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewProfile(userA, uuid.Nil, memberships, matches), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewProfile(uuid.Nil, userA, memberships, matches), false, DenyUnauthenticated)

	// Per-group profile stats: self or shared-group member only; co-player-only
	// relationships see name, avatar, head-to-head, and placed ratings.
	assertDecision(t, testPolicy.CanViewProfileGroupStats(userA, userA, memberships), true, 0)
	assertDecision(t, testPolicy.CanViewProfileGroupStats(userA, userB, memberships), true, 0)
	assertDecision(t, testPolicy.CanViewProfileGroupStats(userA, userC, memberships), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewProfileGroupStats(userB, userC, memberships), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewProfileGroupStats(userA, uuid.Nil, memberships), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewProfileGroupStats(uuid.Nil, userA, memberships), false, DenyUnauthenticated)

	// See a general rating number: self or co-player, once placement is complete
	// and the player is not hidden or banned from the general board.
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userA, true, GeneralBoardEligible, memberships, matches), true, 0)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userA, false, GeneralBoardEligible, memberships, matches), false, DenyForbidden)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userC, true, GeneralBoardEligible, memberships, matches), true, 0)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userC, false, GeneralBoardEligible, memberships, matches), false, DenyForbidden)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userA, true, GeneralBoardHidden, memberships, matches), false, DenyForbidden)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userC, true, GeneralBoardBanned, memberships, matches), false, DenyForbidden)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userA, true, GeneralBoardStatus(""), memberships, matches), false, DenyForbidden)
	// Shared-group alone is not enough for the general rating number.
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userB, true, GeneralBoardEligible, memberships, matches), false, DenyNotFound)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userB, userC, true, GeneralBoardEligible, memberships, matches), false, DenyNotFound)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, userB, true, GeneralBoardHidden, memberships, matches), false, DenyNotFound)
	assertDecision(t, testPolicy.CanSeeGeneralRating(userA, uuid.Nil, true, GeneralBoardEligible, memberships, matches), false, DenyNotFound)
	assertDecision(t, testPolicy.CanSeeGeneralRating(uuid.Nil, userA, true, GeneralBoardEligible, memberships, matches), false, DenyUnauthenticated)
}

func TestLeaderboardOwnAccountAndParticipantRestrictions(t *testing.T) {
	// Appear on the general leaderboard: opt-in + placement-qualified + not
	// hidden/banned.
	if !testPolicy.CanAppearOnGeneralLeaderboard(true, true, GeneralBoardEligible) {
		t.Error("testPolicy.CanAppearOnGeneralLeaderboard(true, true, eligible) = false, want true")
	}
	for _, tc := range []struct {
		optIn     bool
		placement bool
		status    GeneralBoardStatus
	}{
		{true, false, GeneralBoardEligible},
		{false, true, GeneralBoardEligible},
		{false, false, GeneralBoardEligible},
		{true, true, GeneralBoardHidden},
		{true, true, GeneralBoardBanned},
		{true, true, GeneralBoardStatus("")},
	} {
		if testPolicy.CanAppearOnGeneralLeaderboard(tc.optIn, tc.placement, tc.status) {
			t.Errorf("testPolicy.CanAppearOnGeneralLeaderboard(%v, %v, %q) = true, want false", tc.optIn, tc.placement, tc.status)
		}
	}

	// Delete own account.
	assertDecision(t, testPolicy.CanDeleteOwnAccount(userA, userA), true, 0)
	assertDecision(t, testPolicy.CanDeleteOwnAccount(userA, userB), false, DenyForbidden)
	assertDecision(t, testPolicy.CanDeleteOwnAccount(userA, uuid.Nil), false, DenyForbidden)
	assertDecision(t, testPolicy.CanDeleteOwnAccount(uuid.Nil, userA), false, DenyUnauthenticated)

	// A participant without a membership acts on their match and nothing else:
	// no group access, no rights on other matches, and no authority over groups.
	groupID := groupA
	theirMatch := Match{
		ID:          matchID,
		GroupID:     &groupID,
		SubmittedBy: idPtr(userA),
		State:       MatchStatePending,
		Participants: []Participant{
			{UserID: userA, Side: SideA},
			{UserID: userC, Side: SideB},
		},
	}
	otherMatch := Match{
		ID:      otherID,
		GroupID: &groupID,
		Participants: []Participant{
			{UserID: userA, Side: SideA},
			{UserID: userB, Side: SideB},
		},
	}
	participant := userC
	now := time.Now().UTC()

	assertDecision(t, testPolicy.CanViewMatch(participant, theirMatch, nil), true, 0)
	assertDecision(t, testPolicy.CanShareMatch(participant, theirMatch, nil), true, 0)
	assertDecision(t, testPolicy.CanSubmitResult(participant, theirMatch), true, 0)
	assertDecision(t, testPolicy.CanConfirmResult(participant, theirMatch), true, 0)
	assertDecision(t, testPolicy.CanDisputeResult(participant, theirMatch, now), true, 0)

	assertDecision(t, testPolicy.CanViewGroup(participant, groupA, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanCreateMatch(participant, groupA, nil, MatchCreationMembers), false, DenyNotFound)
	assertDecision(t, testPolicy.CanManageGroup(participant, groupA, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanDeleteGroup(participant, groupA, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanViewMatch(participant, otherMatch, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanShareMatch(participant, otherMatch, nil), false, DenyNotFound)
	assertDecision(t, testPolicy.CanSubmitResult(participant, otherMatch), false, DenyNotFound)
	assertDecision(t, testPolicy.CanConfirmResult(participant, otherMatch), false, DenyNotFound)
	assertDecision(t, testPolicy.CanResolveGroupMatch(Actor{UserID: participant}, theirMatch, nil), false, DenyNotFound)
}
