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

func TestConflictOfInterestForResolveAndEdit(t *testing.T) {
	policy := NewPolicyService()
	group := id(0x10)
	owner, admin1, admin2, member, outsider, player := id(1), id(2), id(3), id(4), id(5), id(6)
	ownerMembership := &Membership{UserID: owner, GroupID: group, Role: RoleOwner}
	admin1Membership := &Membership{UserID: admin1, GroupID: group, Role: RoleAdmin}
	admin2Membership := &Membership{UserID: admin2, GroupID: group, Role: RoleAdmin}
	memberMembership := &Membership{UserID: member, GroupID: group, Role: RoleMember}
	ownerManager := Manager{UserID: owner, Role: RoleOwner}
	admin1Manager := Manager{UserID: admin1, Role: RoleAdmin}
	admin2Manager := Manager{UserID: admin2, Role: RoleAdmin}
	participant := func(userID uuid.UUID) Participant {
		return Participant{UserID: userID, Side: SideA}
	}
	baseMatch := Match{ID: id(0x20), GroupID: group, State: MatchStateDisputed}

	tests := []struct {
		name         string
		actor        Actor
		membership   *Membership
		managers     []Manager
		participants []Participant
		wantAllowed  bool
		wantReason   DenyReason
	}{
		{
			name:        "owner-only group owner not playing",
			actor:       Actor{UserID: owner},
			membership:  ownerMembership,
			managers:    []Manager{ownerManager},
			wantAllowed: true,
		},
		{
			name:         "owner-only group owner playing",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{ownerManager},
			participants: []Participant{participant(owner), participant(member)},
			wantAllowed:  true,
		},
		{
			name:         "participating owner denied when non-participating admin exists",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{ownerManager, admin1Manager},
			participants: []Participant{participant(owner), participant(member)},
			wantReason:   DenyForbidden,
		},
		{
			name:         "non-participating admin allowed when owner plays",
			actor:        Actor{UserID: admin1},
			membership:   admin1Membership,
			managers:     []Manager{ownerManager, admin1Manager},
			participants: []Participant{participant(owner), participant(member)},
			wantAllowed:  true,
		},
		{
			name:         "non-participating owner allowed when admin plays",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{ownerManager, admin1Manager},
			participants: []Participant{participant(admin1), participant(member)},
			wantAllowed:  true,
		},
		{
			name:         "participating admin denied when owner does not play",
			actor:        Actor{UserID: admin1},
			membership:   admin1Membership,
			managers:     []Manager{ownerManager, admin1Manager},
			participants: []Participant{participant(admin1), participant(member)},
			wantReason:   DenyForbidden,
		},
		{
			name:        "all managers non-participating allowed",
			actor:       Actor{UserID: owner},
			membership:  ownerMembership,
			managers:    []Manager{ownerManager, admin1Manager},
			wantAllowed: true,
		},
		{
			name:         "participating owner allowed when all managers played",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{ownerManager, admin1Manager},
			participants: []Participant{participant(owner), participant(admin1)},
			wantAllowed:  true,
		},
		{
			name:         "participating admin denied when all managers played",
			actor:        Actor{UserID: admin1},
			membership:   admin1Membership,
			managers:     []Manager{ownerManager, admin1Manager},
			participants: []Participant{participant(owner), participant(admin1)},
			wantReason:   DenyForbidden,
		},
		{
			name:         "owner allowed when owner non-participating and all admins play",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{ownerManager, admin1Manager, admin2Manager},
			participants: []Participant{participant(admin1), participant(admin2)},
			wantAllowed:  true,
		},
		{
			name:         "two admins split: non-participating admin allowed",
			actor:        Actor{UserID: admin1},
			membership:   admin1Membership,
			managers:     []Manager{ownerManager, admin1Manager, admin2Manager},
			participants: []Participant{participant(owner), participant(admin2)},
			wantAllowed:  true,
		},
		{
			name:         "two admins split: participating admin denied",
			actor:        Actor{UserID: admin2},
			membership:   admin2Membership,
			managers:     []Manager{ownerManager, admin1Manager, admin2Manager},
			participants: []Participant{participant(owner), participant(admin2)},
			wantReason:   DenyForbidden,
		},
		{
			name:         "two admins split: participating owner denied",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{ownerManager, admin1Manager, admin2Manager},
			participants: []Participant{participant(owner), participant(admin2)},
			wantReason:   DenyForbidden,
		},
		{
			name:         "doubles participating owner allowed when every manager played",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{ownerManager, admin1Manager},
			participants: []Participant{participant(owner), participant(admin1), participant(member), participant(player)},
			wantAllowed:  true,
		},
		{
			name:         "doubles non-participating admin allowed",
			actor:        Actor{UserID: admin1},
			membership:   admin1Membership,
			managers:     []Manager{ownerManager, admin1Manager, admin2Manager},
			participants: []Participant{participant(owner), participant(admin2), participant(member), participant(player)},
			wantAllowed:  true,
		},
		{
			name:         "ordinary member forbidden",
			actor:        Actor{UserID: member},
			membership:   memberMembership,
			managers:     []Manager{ownerManager},
			participants: []Participant{participant(owner), participant(member)},
			wantReason:   DenyForbidden,
		},
		{
			name:       "non-member not found",
			actor:      Actor{UserID: outsider},
			managers:   []Manager{ownerManager},
			wantReason: DenyNotFound,
		},
		{
			name:       "unauthenticated denied",
			actor:      Actor{},
			membership: ownerMembership,
			managers:   []Manager{ownerManager},
			wantReason: DenyUnauthenticated,
		},
		{
			name:         "stale owner membership with admin roster denied",
			actor:        Actor{UserID: owner},
			membership:   ownerMembership,
			managers:     []Manager{{UserID: owner, Role: RoleAdmin}},
			participants: []Participant{participant(owner)},
			wantReason:   DenyForbidden,
		},
		{
			name:         "member membership with stale owner roster denied",
			actor:        Actor{UserID: member},
			membership:   memberMembership,
			managers:     []Manager{{UserID: member, Role: RoleOwner}},
			participants: []Participant{participant(member)},
			wantReason:   DenyForbidden,
		},
		{
			name:         "transferred ownership participating admin denied",
			actor:        Actor{UserID: owner},
			membership:   &Membership{UserID: owner, GroupID: group, Role: RoleAdmin},
			managers:     []Manager{{UserID: admin1, Role: RoleOwner}, {UserID: owner, Role: RoleAdmin}},
			participants: []Participant{participant(owner), participant(admin1)},
			wantReason:   DenyForbidden,
		},
		{
			name:         "transferred ownership new owner allowed",
			actor:        Actor{UserID: admin1},
			membership:   &Membership{UserID: admin1, GroupID: group, Role: RoleOwner},
			managers:     []Manager{{UserID: admin1, Role: RoleOwner}, {UserID: owner, Role: RoleAdmin}},
			participants: []Participant{participant(owner), participant(admin1)},
			wantAllowed:  true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			match := baseMatch
			match.Participants = tc.participants
			checks := map[string]Decision{
				"resolve": policy.CanResolveMatch(tc.actor, match, tc.membership, tc.managers),
				"edit":    policy.CanEditMatch(tc.actor, match, tc.membership, tc.managers),
			}
			for operation, decision := range checks {
				if decision.Allowed() != tc.wantAllowed {
					t.Errorf("%s allowed = %t, want %t", operation, decision.Allowed(), tc.wantAllowed)
				}
				if !tc.wantAllowed && decision.Reason() != tc.wantReason {
					t.Errorf("%s denial reason = %v, want %v", operation, decision.Reason(), tc.wantReason)
				}
			}
		})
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
