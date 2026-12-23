package policy

import (
	"testing"

	"github.com/google/uuid"
)

func id(n byte) uuid.UUID {
	var u uuid.UUID
	u[15] = n
	return u
}

func TestGroupOnlyMatchPolicies(t *testing.T) {
	policy := NewPolicyService()
	group := id(0x10)
	owner := id(1)
	member := id(3)
	outsider := id(4)

	ownerMembership := &Membership{UserID: owner, GroupID: group, Role: RoleOwner}
	memberMembership := &Membership{UserID: member, GroupID: group, Role: RoleMember}

	match := Match{
		ID:          id(0x20),
		GroupID:     group,
		SubmittedBy: ptrID(member),
		State:       MatchStatePending,
		Participants: []Participant{
			{UserID: member, Side: SideA},
			{UserID: owner, Side: SideB},
		},
	}

	if decision := policy.CanCreateMatch(outsider, group, nil, MatchCreationMembers); decision.Allowed() {
		t.Fatal("outsider created match in group")
	}
	if decision := policy.CanCreateMatch(member, group, memberMembership, MatchCreationMembers); !decision.Allowed() {
		t.Fatal("member denied match creation")
	}
	if decision := policy.CanCreateMatch(member, group, memberMembership, MatchCreationAdmins); decision.Allowed() {
		t.Fatal("member created match under admins-only policy")
	}
	if decision := policy.CanCreateMatch(owner, group, ownerMembership, MatchCreationAdmins); !decision.Allowed() {
		t.Fatal("owner denied match creation under admins-only policy")
	}

	if !policy.CanViewMatch(owner, match, ownerMembership).Allowed() {
		t.Fatal("member participant denied match view")
	}
	if policy.CanViewMatch(outsider, match, nil).Allowed() {
		t.Fatal("outsider viewed match")
	}
	formerMember := &Membership{UserID: owner, GroupID: id(0x11), Role: RoleMember}
	if policy.CanViewMatch(owner, match, formerMember).Allowed() {
		t.Fatal("former member viewed match")
	}
	if policy.CanViewMatch(owner, match, nil).Allowed() {
		t.Fatal("participant without current membership viewed match")
	}
	if !policy.CanJoinMatch(Actor{UserID: member}, match, memberMembership).Allowed() {
		t.Fatal("member denied direct join")
	}
	if decision := policy.CanJoinMatch(Actor{UserID: outsider}, match, nil); decision.Allowed() || decision.Reason() != DenyNotFound {
		t.Fatal("outsider direct join should be not found")
	}
	if !policy.CanSubmitResult(member, match).Allowed() || !policy.CanSubmitResult(owner, match).Allowed() {
		t.Fatal("participant denied result submission")
	}
	if policy.CanSubmitResult(outsider, match).Allowed() {
		t.Fatal("non-participant submitted result")
	}
	if !policy.CanConfirmResult(owner, match).Allowed() {
		t.Fatal("opposing participant denied confirm")
	}
	if policy.CanConfirmResult(member, match).Allowed() {
		t.Fatal("submitter confirmed own result")
	}
}

func TestDisputeRequiresOpposingPlayer(t *testing.T) {
	policy := NewPolicyService()
	submitter := id(1)
	opponent := id(2)
	outsider := id(3)
	match := Match{
		ID:          id(0x20),
		GroupID:     id(0x10),
		SubmittedBy: ptrID(submitter),
		State:       MatchStatePending,
		Participants: []Participant{
			{UserID: submitter, Side: SideA},
			{UserID: opponent, Side: SideB},
		},
	}
	if !policy.CanDisputeResult(opponent, match).Allowed() {
		t.Fatal("opponent denied dispute")
	}
	if policy.CanDisputeResult(submitter, match).Allowed() {
		t.Fatal("submitter disputed own result")
	}
	if policy.CanDisputeResult(outsider, match).Allowed() {
		t.Fatal("outsider disputed result")
	}
}

func TestGroupAdminResolvesAndEdits(t *testing.T) {
	policy := NewPolicyService()
	group := id(0x10)
	admin := id(2)
	member := id(3)
	outsider := id(4)
	match := Match{
		ID:      id(0x20),
		GroupID: group,
		State:   MatchStateValid,
	}
	adminMembership := &Membership{UserID: admin, GroupID: group, Role: RoleAdmin}
	memberMembership := &Membership{UserID: member, GroupID: group, Role: RoleMember}
	if !policy.CanResolveMatch(Actor{UserID: admin}, match, adminMembership).Allowed() {
		t.Fatal("admin denied resolve")
	}
	if policy.CanResolveMatch(Actor{UserID: member}, match, memberMembership).Allowed() {
		t.Fatal("member resolved match")
	}
	if policy.CanResolveMatch(Actor{UserID: outsider}, match, nil).Allowed() {
		t.Fatal("outsider resolved match")
	}
	if !policy.CanEditMatch(Actor{UserID: admin}, match, adminMembership).Allowed() {
		t.Fatal("admin denied edit")
	}
}

func TestProfileRelationshipVisibility(t *testing.T) {
	policy := NewPolicyService()
	a, b, c := id(1), id(2), id(3)
	group := id(0x10)
	memberships := []Membership{
		{UserID: a, GroupID: group, Role: RoleMember},
		{UserID: b, GroupID: group, Role: RoleMember},
	}
	if !policy.CanViewProfile(a, a, nil, nil).Allowed() {
		t.Fatal("owner denied own profile")
	}
	if !policy.CanViewProfile(a, b, memberships, nil).Allowed() {
		t.Fatal("shared group member denied profile")
	}
	if policy.CanViewProfile(a, c, memberships, nil).Allowed() {
		t.Fatal("outsider viewed profile")
	}
	coPlayers := []Match{{Participants: []Participant{{UserID: a}, {UserID: c}}}}
	if !policy.CanViewProfile(a, c, memberships, coPlayers).Allowed() {
		t.Fatal("co-player denied profile")
	}
	if policy.CanViewProfileGroupStats(a, c, memberships).Allowed() {
		t.Fatal("co-player-only granted group stats")
	}
}

func ptrID(value uuid.UUID) *uuid.UUID {
	return &value
}
