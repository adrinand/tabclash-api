package groups

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

type fakeGroup struct {
	group     Group
	deleted   bool
	members   map[uuid.UUID]policy.Membership
	memberSeq map[uuid.UUID]int
	invite    string
}

type fakeStore struct {
	groups map[uuid.UUID]*fakeGroup
	seq    int
}

func newFakeStore() *fakeStore {
	return &fakeStore{groups: map[uuid.UUID]*fakeGroup{}}
}

func (f *fakeStore) CreateGroup(_ context.Context, groupID, createdBy uuid.UUID, name, description string, settings GroupSettings, inviteToken string) error {
	g := &fakeGroup{
		group:     Group{ID: groupID, Name: name, Description: description, Settings: settings},
		members:   map[uuid.UUID]policy.Membership{},
		memberSeq: map[uuid.UUID]int{},
		invite:    inviteToken,
	}
	f.groups[groupID] = g
	f.addMember(groupID, createdBy, policy.RoleOwner)
	return nil
}

func (f *fakeStore) addMember(groupID, userID uuid.UUID, role policy.Role) {
	g := f.groups[groupID]
	f.seq++
	g.members[userID] = policy.Membership{UserID: userID, GroupID: groupID, Role: role}
	g.memberSeq[userID] = f.seq
}

func (f *fakeStore) ListGroupsForUser(_ context.Context, userID uuid.UUID) ([]GroupSummary, error) {
	type entry struct {
		summary GroupSummary
		seq     int
	}
	entries := make([]entry, 0)
	for _, g := range f.groups {
		if g.deleted {
			continue
		}
		m, ok := g.members[userID]
		if !ok {
			continue
		}
		entries = append(entries, entry{
			summary: GroupSummary{ID: g.group.ID, Name: g.group.Name, Description: g.group.Description, Role: string(m.Role)},
			seq:     g.memberSeq[userID],
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].seq < entries[j].seq })
	result := make([]GroupSummary, 0, len(entries))
	for _, e := range entries {
		result = append(result, e.summary)
	}
	return result, nil
}

func (f *fakeStore) GetGroup(_ context.Context, groupID uuid.UUID) (Group, error) {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return Group{}, service.ErrNotFound
	}
	return g.group, nil
}

func (f *fakeStore) UpdateGroup(_ context.Context, groupID uuid.UUID, name, description string, settings GroupSettings) error {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return service.ErrNotFound
	}
	g.group.Name = name
	g.group.Description = description
	g.group.Settings = settings
	return nil
}

func (f *fakeStore) SoftDeleteGroup(_ context.Context, groupID uuid.UUID, _ time.Time) error {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return service.ErrNotFound
	}
	g.deleted = true
	g.invite = ""
	return nil
}

func (f *fakeStore) ListMembers(_ context.Context, groupID uuid.UUID) ([]GroupMember, error) {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return nil, service.ErrNotFound
	}
	members := make([]GroupMember, 0, len(g.members))
	for userID, m := range g.members {
		members = append(members, GroupMember{UserID: userID, Name: "User", Role: string(m.Role)})
	}
	rank := map[string]int{GroupRoleOwner: 0, GroupRoleAdmin: 1, GroupRoleMember: 2}
	sort.Slice(members, func(i, j int) bool { return rank[members[i].Role] < rank[members[j].Role] })
	return members, nil
}

func (f *fakeStore) GetMembership(_ context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return policy.Membership{}, false, nil
	}
	m, ok := g.members[userID]
	return m, ok, nil
}

func (f *fakeStore) UpdateMemberRole(_ context.Context, groupID, userID uuid.UUID, role policy.Role) error {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return service.ErrNotFound
	}
	m, ok := g.members[userID]
	if !ok || m.Role == policy.RoleOwner {
		return service.ErrNotFound
	}
	m.Role = role
	g.members[userID] = m
	return nil
}

func (f *fakeStore) DeleteMembership(_ context.Context, groupID, userID uuid.UUID) error {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return service.ErrNotFound
	}
	m, ok := g.members[userID]
	if !ok || m.Role == policy.RoleOwner {
		return service.ErrNotFound
	}
	delete(g.members, userID)
	return nil
}

func (f *fakeStore) TransferOwnership(_ context.Context, groupID, fromUserID, toUserID uuid.UUID) error {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return service.ErrNotFound
	}
	from, ok := g.members[fromUserID]
	if !ok || from.Role != policy.RoleOwner {
		return service.ErrConflict
	}
	to, ok := g.members[toUserID]
	if !ok || to.Role != policy.RoleAdmin {
		return service.ErrConflict
	}
	from.Role = policy.RoleAdmin
	to.Role = policy.RoleOwner
	g.members[fromUserID] = from
	g.members[toUserID] = to
	return nil
}

func (f *fakeStore) EnsureInvite(_ context.Context, groupID, _ uuid.UUID, token string, regenerate bool) (string, error) {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return "", service.ErrNotFound
	}
	if g.invite != "" && !regenerate {
		return g.invite, nil
	}
	g.invite = token
	return token, nil
}

func (f *fakeStore) GetInvite(_ context.Context, groupID uuid.UUID) (string, bool, error) {
	g, ok := f.groups[groupID]
	if !ok || g.deleted || g.invite == "" {
		return "", false, nil
	}
	return g.invite, true, nil
}

func (f *fakeStore) DisableInvites(_ context.Context, groupID uuid.UUID) error {
	g, ok := f.groups[groupID]
	if !ok || g.deleted {
		return service.ErrNotFound
	}
	g.invite = ""
	return nil
}

func (f *fakeStore) JoinByInvite(_ context.Context, token string, userID uuid.UUID) (Group, error) {
	for _, g := range f.groups {
		if g.deleted || g.invite == "" || g.invite != token {
			continue
		}
		if _, ok := g.members[userID]; !ok {
			f.addMember(g.group.ID, userID, policy.RoleMember)
		}
		return Group{
			ID:          g.group.ID,
			Name:        g.group.Name,
			Description: g.group.Description,
			Settings:    g.group.Settings,
			Role:        string(g.members[userID].Role),
		}, nil
	}
	return Group{}, service.ErrNotFound
}

var (
	ownerID  = uuid.MustParse("01900000-0000-7000-8000-000000000001")
	adminID  = uuid.MustParse("01900000-0000-7000-8000-000000000002")
	memberID = uuid.MustParse("01900000-0000-7000-8000-000000000003")
	otherID  = uuid.MustParse("01900000-0000-7000-8000-000000000004")
)

func newTestService() (*Service, *fakeStore) {
	store := newFakeStore()
	return NewService(store, policy.NewPolicyService(), nil), store
}

func createTestGroup(t *testing.T, svc *Service) Group {
	t.Helper()
	group, err := svc.Create(context.Background(), ownerID, "Demo Group", "Foosball night")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return group
}

func TestCreateGroup(t *testing.T) {
	svc, store := newTestService()
	ctx := context.Background()

	group, err := svc.Create(ctx, ownerID, "  Demo Group  ", "Night")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if group.Name != "Demo Group" {
		t.Errorf("name = %q, want trimmed", group.Name)
	}
	if group.Role != GroupRoleOwner {
		t.Errorf("role = %q, want owner", group.Role)
	}
	wantSettings := DefaultSettings()
	if len(group.Settings.Sports) != 2 ||
		!group.Settings.Sports[SportFoosball].Enabled ||
		!group.Settings.Sports[SportTableTennis].Enabled ||
		group.Settings.Sports[SportFoosball].BestOf != (BestOf{}) ||
		group.Settings.Sports[SportTableTennis].BestOf != (BestOf{}) ||
		group.Settings.MatchCreation != MatchCreationMembers ||
		group.Settings.InvitePolicy != InvitePolicyAdmins {
		t.Errorf("settings = %+v, want defaults", group.Settings)
	}
	if !reflect.DeepEqual(group.Settings, wantSettings) {
		t.Errorf("settings = %+v, want %+v", group.Settings, wantSettings)
	}
	if _, ok := store.groups[group.ID].members[ownerID]; !ok {
		t.Error("owner membership was not created")
	}
	if got := store.groups[group.ID].members[ownerID].Role; got != policy.RoleOwner {
		t.Errorf("owner role = %q", got)
	}
	if store.groups[group.ID].invite == "" {
		t.Error("invite token was not created with the group")
	}

	cases := []struct {
		name        string
		actor       uuid.UUID
		nameArg     string
		description string
		want        error
	}{
		{name: "empty name", actor: ownerID, nameArg: "   ", want: service.ErrValidation},
		{name: "long name", actor: ownerID, nameArg: strings.Repeat("a", MaxNameCharacters+1), want: service.ErrValidation},
		{name: "long description", actor: ownerID, nameArg: "G", description: strings.Repeat("b", MaxDescriptionCharacters+1), want: service.ErrValidation},
		{name: "unauthenticated", actor: uuid.Nil, nameArg: "G", want: service.ErrUnauthenticated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Create(ctx, tc.actor, tc.nameArg, tc.description); !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestInviteVisibilityByPolicy(t *testing.T) {
	svc, store := newTestService()
	ctx := context.Background()
	group := createTestGroup(t, svc)
	store.addMember(group.ID, adminID, policy.RoleAdmin)
	store.addMember(group.ID, memberID, policy.RoleMember)
	initialToken := store.groups[group.ID].invite

	// Default policy is admins: owner/admin see the link, members do not.
	ownerView, err := svc.Get(ctx, ownerID, group.ID)
	if err != nil || ownerView.Invite == nil || ownerView.Invite.Token != initialToken {
		t.Fatalf("Get(owner) = %+v, %v; want invite token %q", ownerView.Invite, err, initialToken)
	}
	memberView, err := svc.Get(ctx, memberID, group.ID)
	if err != nil {
		t.Fatalf("Get(member) error = %v", err)
	}
	if memberView.Invite != nil {
		t.Errorf("Get(member) under admins policy invite = %+v, want nil", memberView.Invite)
	}

	// Switching to members reveals the same token without rotating it.
	inviteMembers := InvitePolicyMembers
	if _, err := svc.Update(ctx, ownerID, group.ID, GroupUpdate{
		Settings: &GroupSettingsPatch{InvitePolicy: &inviteMembers},
	}); err != nil {
		t.Fatalf("Update(invite_policy=members) error = %v", err)
	}
	if store.groups[group.ID].invite != initialToken {
		t.Errorf("changing invite_policy rotated token to %q, want %q", store.groups[group.ID].invite, initialToken)
	}
	memberView, err = svc.Get(ctx, memberID, group.ID)
	if err != nil || memberView.Invite == nil || !memberView.Invite.Active || memberView.Invite.Token != initialToken {
		t.Errorf("Get(member) under members policy invite = %+v, %v; want active token %q", memberView.Invite, err, initialToken)
	}
	adminView, err := svc.Get(ctx, adminID, group.ID)
	if err != nil || adminView.Invite == nil || adminView.Invite.Token != initialToken {
		t.Errorf("Get(admin) under members policy invite = %+v, %v; want token %q", adminView.Invite, err, initialToken)
	}

	// Members still cannot manage the link, even when they can see it.
	if _, err := svc.CreateInvite(ctx, memberID, group.ID, false); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member read via CreateInvite error = %v, want ErrForbidden", err)
	}
	if _, err := svc.CreateInvite(ctx, memberID, group.ID, true); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member regenerate error = %v, want ErrForbidden", err)
	}
	if err := svc.DisableInvite(ctx, memberID, group.ID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member disable error = %v, want ErrForbidden", err)
	}

	// No link means null for every viewer, including members under the
	// members policy.
	if err := svc.DisableInvite(ctx, ownerID, group.ID); err != nil {
		t.Fatalf("DisableInvite(owner) error = %v", err)
	}
	memberView, err = svc.Get(ctx, memberID, group.ID)
	if err != nil || memberView.Invite != nil {
		t.Errorf("Get(member) after disable invite = %+v, %v; want nil", memberView.Invite, err)
	}
	freshToken, err := svc.CreateInvite(ctx, ownerID, group.ID, false)
	if err != nil || freshToken == "" || freshToken == initialToken {
		t.Fatalf("re-enable CreateInvite() = %q, %v; want fresh token", freshToken, err)
	}
	memberView, err = svc.Get(ctx, memberID, group.ID)
	if err != nil || memberView.Invite == nil || memberView.Invite.Token != freshToken {
		t.Errorf("Get(member) after re-enable invite = %+v, %v; want fresh token %q", memberView.Invite, err, freshToken)
	}

	// Switching back to admins hides the link again.
	inviteAdmins := InvitePolicyAdmins
	if _, err := svc.Update(ctx, ownerID, group.ID, GroupUpdate{
		Settings: &GroupSettingsPatch{InvitePolicy: &inviteAdmins},
	}); err != nil {
		t.Fatalf("Update(invite_policy=admins) error = %v", err)
	}
	memberView, err = svc.Get(ctx, memberID, group.ID)
	if err != nil || memberView.Invite != nil {
		t.Errorf("Get(member) after reverting to admins invite = %+v, %v; want nil", memberView.Invite, err)
	}
}

func TestListAndGetGroup(t *testing.T) {
	svc, store := newTestService()
	ctx := context.Background()
	group := createTestGroup(t, svc)
	store.addMember(group.ID, adminID, policy.RoleAdmin)
	store.addMember(group.ID, memberID, policy.RoleMember)

	listed, err := svc.List(ctx, memberID)
	if err != nil || len(listed) != 1 || listed[0].Role != GroupRoleMember {
		t.Fatalf("List(member) = %+v, %v", listed, err)
	}
	listed, err = svc.List(ctx, otherID)
	if err != nil || len(listed) != 0 {
		t.Fatalf("List(outsider) = %+v, %v", listed, err)
	}

	got, err := svc.Get(ctx, adminID, group.ID)
	if err != nil || got.Role != GroupRoleAdmin {
		t.Fatalf("Get(admin) = %+v, %v", got, err)
	}
	if got.Invite == nil || !got.Invite.Active || got.Invite.Token != store.groups[group.ID].invite {
		t.Errorf("Get(admin) invite = %+v, want the group's active token", got.Invite)
	}
	memberView, err := svc.Get(ctx, memberID, group.ID)
	if err != nil {
		t.Fatalf("Get(member) error = %v", err)
	}
	if memberView.Invite != nil {
		t.Errorf("Get(member) invite = %+v, want nil", memberView.Invite)
	}
	if _, err := svc.Get(ctx, otherID, group.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Get(outsider) error = %v, want ErrNotFound", err)
	}

	if err := svc.Delete(ctx, ownerID, group.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := svc.Get(ctx, ownerID, group.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Get(deleted) error = %v, want ErrNotFound", err)
	}
	if listed, _ := svc.List(ctx, ownerID); len(listed) != 0 {
		t.Errorf("List after delete = %+v, want empty", listed)
	}
}

func TestUpdateGroup(t *testing.T) {
	svc, store := newTestService()
	ctx := context.Background()
	group := createTestGroup(t, svc)
	store.addMember(group.ID, adminID, policy.RoleAdmin)
	store.addMember(group.ID, memberID, policy.RoleMember)

	newName := "Renamed"
	newBest := BestOf{Fixed: true, Value: 5}
	inviteMembers := InvitePolicyMembers
	updated, err := svc.Update(ctx, adminID, group.ID, GroupUpdate{
		Name: &newName,
		Settings: &GroupSettingsPatch{
			Sports: map[string]SportSettingsPatch{
				SportFoosball: {BestOf: &newBest},
			},
			InvitePolicy: &inviteMembers,
		},
	})
	if err != nil {
		t.Fatalf("Update(admin) error = %v", err)
	}
	if updated.Name != "Renamed" || updated.Description != "Foosball night" {
		t.Errorf("name/description = %q / %q", updated.Name, updated.Description)
	}
	if updated.Settings.Sports[SportFoosball].BestOf != newBest ||
		updated.Settings.Sports[SportTableTennis].BestOf != (BestOf{}) {
		t.Errorf("sports = %+v, want foosball fixed at %+v and table tennis any", updated.Settings.Sports, newBest)
	}
	if updated.Settings.InvitePolicy != InvitePolicyMembers {
		t.Errorf("invite policy = %q", updated.Settings.InvitePolicy)
	}
	if updated.Settings.MatchCreation != MatchCreationMembers {
		t.Errorf("match creation changed to %q", updated.Settings.MatchCreation)
	}
	if updated.Role != GroupRoleAdmin {
		t.Errorf("role = %q, want admin", updated.Role)
	}

	// PATCH with only one setting must leave name and other settings alone.
	disabled := false
	updated, err = svc.Update(ctx, ownerID, group.ID, GroupUpdate{
		Settings: &GroupSettingsPatch{
			Sports: map[string]SportSettingsPatch{
				SportFoosball: {Enabled: &disabled},
			},
		},
	})
	if err != nil {
		t.Fatalf("Update(owner disable sport) error = %v", err)
	}
	if updated.Settings.Sports[SportFoosball].Enabled {
		t.Error("foosball was not disabled")
	}
	if updated.Settings.Sports[SportFoosball].BestOf != newBest {
		t.Errorf("foosball best_of = %+v, want preserved %+v", updated.Settings.Sports[SportFoosball].BestOf, newBest)
	}
	if !updated.Settings.Sports[SportTableTennis].Enabled {
		t.Error("table tennis was disabled")
	}
	if updated.Name != "Renamed" {
		t.Errorf("name = %q, want unchanged", updated.Name)
	}

	even := BestOf{Fixed: true, Value: 8}
	low := BestOf{Fixed: true, Value: -1}
	unknownSport := map[string]SportSettingsPatch{"chess": {}}
	unknownSetting := "everyone"
	allDisabled := map[string]SportSettingsPatch{
		SportFoosball:    {Enabled: &disabled},
		SportTableTennis: {Enabled: &disabled},
	}
	tooLong := strings.Repeat("a", MaxNameCharacters+1)
	badCases := []struct {
		name  string
		actor uuid.UUID
		input GroupUpdate
		want  error
	}{
		{name: "member forbidden", actor: memberID, input: GroupUpdate{Name: strPtr("X")}, want: service.ErrForbidden},
		{name: "outsider", actor: otherID, input: GroupUpdate{Name: strPtr("X")}, want: service.ErrNotFound},
		{name: "empty update", actor: ownerID, input: GroupUpdate{}, want: service.ErrValidation},
		{name: "long name", actor: ownerID, input: GroupUpdate{Name: &tooLong}, want: service.ErrValidation},
		{name: "even best_of", actor: ownerID, input: GroupUpdate{Settings: &GroupSettingsPatch{Sports: map[string]SportSettingsPatch{SportTableTennis: {BestOf: &even}}}}, want: service.ErrValidation},
		{name: "out of range", actor: ownerID, input: GroupUpdate{Settings: &GroupSettingsPatch{Sports: map[string]SportSettingsPatch{SportFoosball: {BestOf: &low}}}}, want: service.ErrValidation},
		{name: "unknown sport", actor: ownerID, input: GroupUpdate{Settings: &GroupSettingsPatch{Sports: unknownSport}}, want: service.ErrValidation},
		{name: "all sports disabled", actor: ownerID, input: GroupUpdate{Settings: &GroupSettingsPatch{Sports: allDisabled}}, want: service.ErrValidation},
		{name: "unknown match creation", actor: ownerID, input: GroupUpdate{Settings: &GroupSettingsPatch{MatchCreation: &unknownSetting}}, want: service.ErrValidation},
		{name: "unknown invite policy", actor: ownerID, input: GroupUpdate{Settings: &GroupSettingsPatch{InvitePolicy: &unknownSetting}}, want: service.ErrValidation},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.Update(ctx, tc.actor, group.ID, tc.input); !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestMembersRolesAndOwnership(t *testing.T) {
	svc, store := newTestService()
	ctx := context.Background()
	group := createTestGroup(t, svc)
	store.addMember(group.ID, adminID, policy.RoleAdmin)
	store.addMember(group.ID, memberID, policy.RoleMember)

	members, err := svc.ListMembers(ctx, memberID, group.ID)
	if err != nil || len(members) != 3 || members[0].Role != GroupRoleOwner {
		t.Fatalf("ListMembers() = %+v, %v", members, err)
	}
	if _, err := svc.ListMembers(ctx, otherID, group.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("ListMembers(outsider) error = %v", err)
	}

	// Promote member -> admin, then demote back.
	role, err := svc.ChangeMemberRole(ctx, ownerID, group.ID, memberID, GroupRoleAdmin)
	if err != nil || role.Role != GroupRoleAdmin || role.UserID != memberID {
		t.Fatalf("ChangeMemberRole(promote) = %+v, %v", role, err)
	}
	if store.groups[group.ID].members[memberID].Role != policy.RoleAdmin {
		t.Error("membership not promoted")
	}
	if _, err := svc.ChangeMemberRole(ctx, adminID, group.ID, memberID, GroupRoleMember); err != nil {
		t.Fatalf("ChangeMemberRole(demote) error = %v", err)
	}

	cases := []struct {
		name  string
		actor uuid.UUID
		role  string
		want  error
	}{
		{name: "invalid role", actor: ownerID, role: "owner", want: service.ErrValidation},
		{name: "bogus role", actor: ownerID, role: "superuser", want: service.ErrValidation},
		{name: "member cannot promote", actor: memberID, role: GroupRoleAdmin, want: service.ErrForbidden},
		{name: "outsider", actor: otherID, role: GroupRoleAdmin, want: service.ErrNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.ChangeMemberRole(ctx, tc.actor, group.ID, memberID, tc.role); !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
	// The owner cannot be targeted.
	if _, err := svc.ChangeMemberRole(ctx, adminID, group.ID, ownerID, GroupRoleMember); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("demote owner error = %v, want ErrForbidden", err)
	}
	if err := svc.RemoveMember(ctx, adminID, group.ID, ownerID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("remove owner error = %v, want ErrForbidden", err)
	}

	// Remove an ordinary member; their membership disappears.
	if err := svc.RemoveMember(ctx, adminID, group.ID, memberID); err != nil {
		t.Fatalf("RemoveMember() error = %v", err)
	}
	if _, ok := store.groups[group.ID].members[memberID]; ok {
		t.Error("membership was not deleted")
	}
	if err := svc.RemoveMember(ctx, memberID, group.ID, adminID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("removed member error = %v, want ErrNotFound", err)
	}

	// Ownership transfer: owner only, target must be an existing admin.
	store.addMember(group.ID, memberID, policy.RoleMember)
	if err := svc.TransferOwnership(ctx, adminID, group.ID, memberID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("transfer by admin error = %v, want ErrForbidden", err)
	}
	if err := svc.TransferOwnership(ctx, ownerID, group.ID, memberID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("transfer to member error = %v, want ErrForbidden", err)
	}
	if err := svc.TransferOwnership(ctx, ownerID, group.ID, adminID); err != nil {
		t.Fatalf("TransferOwnership() error = %v", err)
	}
	if store.groups[group.ID].members[ownerID].Role != policy.RoleAdmin {
		t.Errorf("old owner role = %q, want admin", store.groups[group.ID].members[ownerID].Role)
	}
	if store.groups[group.ID].members[adminID].Role != policy.RoleOwner {
		t.Errorf("new owner role = %q, want owner", store.groups[group.ID].members[adminID].Role)
	}
	owners := 0
	for _, m := range store.groups[group.ID].members {
		if m.Role == policy.RoleOwner {
			owners++
		}
	}
	if owners != 1 {
		t.Errorf("owners = %d, want 1", owners)
	}
}

func TestLeaveGroup(t *testing.T) {
	svc, store := newTestService()
	ctx := context.Background()
	group := createTestGroup(t, svc)
	store.addMember(group.ID, adminID, policy.RoleAdmin)
	store.addMember(group.ID, memberID, policy.RoleMember)

	// A member still cannot remove someone else.
	if err := svc.RemoveMember(ctx, memberID, group.ID, adminID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member removing another member error = %v, want ErrForbidden", err)
	}

	// A member leaves by targeting themselves.
	if err := svc.RemoveMember(ctx, memberID, group.ID, memberID); err != nil {
		t.Fatalf("member self-leave error = %v", err)
	}
	if _, ok := store.groups[group.ID].members[memberID]; ok {
		t.Error("member membership was not deleted")
	}
	if _, err := svc.Get(ctx, memberID, group.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Get(former member) error = %v, want ErrNotFound", err)
	}
	if listed, err := svc.List(ctx, memberID); err != nil || len(listed) != 0 {
		t.Errorf("List(former member) = %+v, %v; want empty", listed, err)
	}

	// An admin may also leave.
	if err := svc.RemoveMember(ctx, adminID, group.ID, adminID); err != nil {
		t.Fatalf("admin self-leave error = %v", err)
	}
	if _, ok := store.groups[group.ID].members[adminID]; ok {
		t.Error("admin membership was not deleted")
	}

	// The owner cannot leave and remains in place.
	if err := svc.RemoveMember(ctx, ownerID, group.ID, ownerID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("owner self-leave error = %v, want ErrForbidden", err)
	}
	if store.groups[group.ID].members[ownerID].Role != policy.RoleOwner {
		t.Error("owner membership changed after denied leave")
	}

	// Leaving twice is a 404.
	if err := svc.RemoveMember(ctx, memberID, group.ID, memberID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("second self-leave error = %v, want ErrNotFound", err)
	}
}

func TestInvites(t *testing.T) {
	svc, store := newTestService()
	ctx := context.Background()
	group := createTestGroup(t, svc)
	store.addMember(group.ID, adminID, policy.RoleAdmin)
	store.addMember(group.ID, memberID, policy.RoleMember)

	if _, err := svc.CreateInvite(ctx, memberID, group.ID, false); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member create invite error = %v, want ErrForbidden", err)
	}
	if _, err := svc.CreateInvite(ctx, otherID, group.ID, false); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("outsider create invite error = %v, want ErrNotFound", err)
	}

	initial := store.groups[group.ID].invite
	first, err := svc.CreateInvite(ctx, adminID, group.ID, false)
	if err != nil || first == "" || first != initial {
		t.Fatalf("CreateInvite() = %q, %v; want existing token %q", first, err, initial)
	}
	again, err := svc.CreateInvite(ctx, adminID, group.ID, false)
	if err != nil || again != first {
		t.Errorf("idempotent create = %q, %v; want %q", again, err, first)
	}
	rotated, err := svc.CreateInvite(ctx, ownerID, group.ID, true)
	if err != nil || rotated == "" || rotated == first {
		t.Errorf("regenerate = %q, %v; want a new token", rotated, err)
	}
	detail, err := svc.Get(ctx, adminID, group.ID)
	if err != nil || detail.Invite == nil || detail.Invite.Token != rotated || !detail.Invite.Active {
		t.Fatalf("Get(admin) after regenerate = %+v, %v; want rotated token", detail.Invite, err)
	}

	// The old token is dead; the rotated one joins as a member.
	if _, err := svc.Join(ctx, otherID, first); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("join with rotated-out token error = %v, want ErrNotFound", err)
	}
	joined, err := svc.Join(ctx, otherID, rotated)
	if err != nil || joined.Role != GroupRoleMember || joined.ID != group.ID {
		t.Fatalf("Join() = %+v, %v", joined, err)
	}
	if store.groups[group.ID].members[otherID].Role != policy.RoleMember {
		t.Error("joiner was not added as member")
	}

	// Joining again is idempotent and keeps an existing role.
	rejoined, err := svc.Join(ctx, otherID, rotated)
	if err != nil || rejoined.Role != GroupRoleMember {
		t.Fatalf("rejoin = %+v, %v", rejoined, err)
	}
	rejoinedAdmin, err := svc.Join(ctx, adminID, rotated)
	if err != nil || rejoinedAdmin.Role != GroupRoleAdmin {
		t.Errorf("admin rejoin = %+v, %v; want admin role", rejoinedAdmin, err)
	}

	// Disabling removes the token; re-enabling issues a fresh one.
	if err := svc.DisableInvite(ctx, memberID, group.ID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member disable invite error = %v, want ErrForbidden", err)
	}
	if err := svc.DisableInvite(ctx, ownerID, group.ID); err != nil {
		t.Fatalf("DisableInvite() error = %v", err)
	}
	if store.groups[group.ID].invite != "" {
		t.Error("disabled invite row was not removed")
	}
	detail, err = svc.Get(ctx, adminID, group.ID)
	if err != nil || detail.Invite != nil {
		t.Errorf("Get(admin) after disable = %+v, %v; want nil invite", detail.Invite, err)
	}
	if _, err := svc.Join(ctx, memberID, rotated); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("join with disabled token error = %v, want ErrNotFound", err)
	}
	token, err := svc.CreateInvite(ctx, ownerID, group.ID, false)
	if err != nil || token == "" || token == rotated {
		t.Fatalf("re-enable CreateInvite() = %q, %v; want fresh token", token, err)
	}
	detail, err = svc.Get(ctx, adminID, group.ID)
	if err != nil || detail.Invite == nil || detail.Invite.Token != token || !detail.Invite.Active {
		t.Errorf("Get(admin) after re-enable = %+v, %v; want fresh token", detail.Invite, err)
	}

	// Soft delete also removes the invite and hides the group.
	if err := svc.Delete(ctx, memberID, group.ID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member delete group error = %v, want ErrForbidden", err)
	}
	if err := svc.Delete(ctx, ownerID, group.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := svc.Join(ctx, otherID, token); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("join after delete error = %v, want ErrNotFound", err)
	}
	if _, err := svc.Get(ctx, ownerID, group.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("get after delete error = %v, want ErrNotFound", err)
	}
}

func TestJoinValidation(t *testing.T) {
	svc, _ := newTestService()
	ctx := context.Background()
	if _, err := svc.Join(ctx, uuid.Nil, "token"); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("unauthenticated join error = %v", err)
	}
	if _, err := svc.Join(ctx, ownerID, "   "); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("blank token error = %v", err)
	}
}

func strPtr(value string) *string { return &value }

type fakeStreamRevoker struct {
	memberships []string
	groups      []uuid.UUID
}

func (f *fakeStreamRevoker) RevokeMembership(_ context.Context, groupID, userID uuid.UUID) {
	f.memberships = append(f.memberships, groupID.String()+":"+userID.String())
}

func (f *fakeStreamRevoker) RevokeGroup(_ context.Context, groupID uuid.UUID) {
	f.groups = append(f.groups, groupID)
}

func TestMembershipAndGroupChangesPublishStreamRevocation(t *testing.T) {
	store := newFakeStore()
	revoker := &fakeStreamRevoker{}
	svc := NewService(store, policy.NewPolicyService(), revoker)
	ctx := context.Background()
	group := createTestGroup(t, svc)
	store.addMember(group.ID, memberID, policy.RoleMember)

	if err := svc.RemoveMember(ctx, memberID, group.ID, memberID); err != nil {
		t.Fatalf("RemoveMember() error = %v", err)
	}
	if err := svc.Delete(ctx, ownerID, group.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	wantMembership := group.ID.String() + ":" + memberID.String()
	if len(revoker.memberships) != 1 || revoker.memberships[0] != wantMembership {
		t.Errorf("revoked memberships = %v, want [%s]", revoker.memberships, wantMembership)
	}
	if len(revoker.groups) != 1 || revoker.groups[0] != group.ID {
		t.Errorf("revoked groups = %v, want [%s]", revoker.groups, group.ID)
	}
}
