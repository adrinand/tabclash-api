package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	"github.com/adrinand/tabclash-api/internal/store"
)

func TestGroupsStoreLifecycle(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "last")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	ownerID, adminID, memberID, joinerID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, u := range []uuid.UUID{ownerID, adminID, memberID, joinerID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'User')`, u)
	}

	groupsStore := store.NewGroupsStore(pool)
	groupID := uuid.New()
	settings := groups.GroupSettings{
		Sports: map[string]groups.SportSettings{
			groups.SportFoosball:    {Enabled: true, BestOf: groups.BestOf{Fixed: true, Value: 3}},
			groups.SportTableTennis: {Enabled: false},
		},
		MatchCreation: groups.MatchCreationMembers,
		InvitePolicy:  groups.InvitePolicyAdmins,
	}

	const initialToken = "initial-invite-token"
	if err := groupsStore.CreateGroup(ctx, groupID, ownerID, "Demo Group", "Night", settings, initialToken); err != nil {
		t.Fatalf("CreateGroup() error = %v", err)
	}

	// Group creation inserts the invite row in the same transaction.
	var (
		inviteCreatedBy uuid.UUID
		inviteToken     string
		inviteCount     int
	)
	if err := pool.QueryRow(ctx, `
		SELECT count(*) OVER (), created_by, token
		FROM invites WHERE group_id = $1
	`, groupID).Scan(&inviteCount, &inviteCreatedBy, &inviteToken); err != nil {
		t.Fatalf("query created invite: %v", err)
	}
	if inviteCount != 1 || inviteCreatedBy != ownerID || inviteToken != initialToken {
		t.Errorf("created invite = count %d, created_by %v, token %q; want 1, %v, %q",
			inviteCount, inviteCreatedBy, inviteToken, ownerID, initialToken)
	}
	if token, ok, err := groupsStore.GetInvite(ctx, groupID); err != nil || !ok || token != initialToken {
		t.Errorf("GetInvite(after create) = %q, %v, %v; want %q, true", token, ok, err, initialToken)
	}

	membership, ok, err := groupsStore.GetMembership(ctx, groupID, ownerID)
	if err != nil || !ok || membership.Role != policy.RoleOwner {
		t.Fatalf("owner membership = %+v, %v, %v", membership, ok, err)
	}
	if _, ok, err := groupsStore.GetMembership(ctx, groupID, joinerID); err != nil || ok {
		t.Errorf("outsider membership ok = %v, err = %v", ok, err)
	}

	listed, err := groupsStore.ListGroupsForUser(ctx, ownerID)
	if err != nil || len(listed) != 1 || listed[0].ID != groupID || listed[0].Role != groups.GroupRoleOwner {
		t.Fatalf("ListGroupsForUser() = %+v, %v", listed, err)
	}
	if listed, err := groupsStore.ListGroupsForUser(ctx, joinerID); err != nil || len(listed) != 0 {
		t.Errorf("outsider list = %+v, %v", listed, err)
	}

	loaded, err := groupsStore.GetGroup(ctx, groupID)
	if err != nil || loaded.Name != "Demo Group" || loaded.Description != "Night" ||
		len(loaded.Settings.Sports) != 2 ||
		loaded.Settings.Sports[groups.SportFoosball].BestOf != (groups.BestOf{Fixed: true, Value: 3}) ||
		loaded.Settings.Sports[groups.SportTableTennis].Enabled ||
		loaded.Settings.Sports[groups.SportTableTennis].BestOf != (groups.BestOf{}) ||
		loaded.Settings.InvitePolicy != groups.InvitePolicyAdmins {
		t.Fatalf("GetGroup() = %+v, %v", loaded, err)
	}

	updatedSettings := settings
	updatedSettings.InvitePolicy = groups.InvitePolicyMembers
	if err := groupsStore.UpdateGroup(ctx, groupID, "Renamed", "Updated", updatedSettings); err != nil {
		t.Fatalf("UpdateGroup() error = %v", err)
	}
	loaded, err = groupsStore.GetGroup(ctx, groupID)
	if err != nil || loaded.Name != "Renamed" || loaded.Description != "Updated" || loaded.Settings.InvitePolicy != groups.InvitePolicyMembers {
		t.Fatalf("GetGroup() after update = %+v, %v", loaded, err)
	}

	// Add an admin and a member directly, then verify role updates and removal.
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'admin')`, adminID, groupID)
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'member')`, memberID, groupID)

	members, err := groupsStore.ListMembers(ctx, groupID)
	if err != nil || len(members) != 3 {
		t.Fatalf("ListMembers() = %+v, %v", members, err)
	}
	if members[0].UserID != ownerID || members[0].Role != groups.GroupRoleOwner ||
		members[1].UserID != adminID || members[1].Role != groups.GroupRoleAdmin ||
		members[2].UserID != memberID || members[2].Role != groups.GroupRoleMember {
		t.Errorf("member order = %+v", members)
	}

	if err := groupsStore.UpdateMemberRole(ctx, groupID, memberID, policy.RoleAdmin); err != nil {
		t.Fatalf("UpdateMemberRole() error = %v", err)
	}
	if err := groupsStore.UpdateMemberRole(ctx, groupID, ownerID, policy.RoleMember); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("demote owner error = %v, want ErrNotFound", err)
	}
	if err := groupsStore.DeleteMembership(ctx, groupID, ownerID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("delete owner membership error = %v, want ErrNotFound", err)
	}
	if err := groupsStore.DeleteMembership(ctx, groupID, memberID); err != nil {
		t.Fatalf("DeleteMembership() error = %v", err)
	}
	if _, ok, err := groupsStore.GetMembership(ctx, groupID, memberID); err != nil || ok {
		t.Errorf("removed membership ok = %v, err = %v", ok, err)
	}

	// Invites: one row per group created with the group. EnsureInvite returns
	// the existing token, regenerating replaces it in place.
	token1, err := groupsStore.EnsureInvite(ctx, groupID, adminID, "unused-token", false)
	if err != nil || token1 != initialToken {
		t.Fatalf("EnsureInvite(existing) = %q, %v; want %q", token1, err, initialToken)
	}
	existingCreatedBy := uuid.UUID{}
	if err := pool.QueryRow(ctx, `SELECT created_by FROM invites WHERE group_id = $1`, groupID).Scan(&existingCreatedBy); err != nil {
		t.Fatalf("query invite created_by: %v", err)
	}
	if existingCreatedBy != ownerID {
		t.Errorf("created_by after non-regenerating read = %v, want %v", existingCreatedBy, ownerID)
	}

	rotated, err := groupsStore.EnsureInvite(ctx, groupID, adminID, "token-2", true)
	if err != nil || rotated != "token-2" {
		t.Fatalf("EnsureInvite(regenerate) = %q, %v", rotated, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE group_id = $1`, groupID).Scan(&inviteCount); err != nil {
		t.Fatalf("query invite count after rotate: %v", err)
	}
	if inviteCount != 1 {
		t.Errorf("invite rows after rotate = %d, want 1 (in-place update)", inviteCount)
	}
	if err := pool.QueryRow(ctx, `SELECT created_by FROM invites WHERE group_id = $1`, groupID).Scan(&inviteCreatedBy); err != nil {
		t.Fatalf("query invite created_by after rotate: %v", err)
	}
	if inviteCreatedBy != adminID {
		t.Errorf("created_by after regenerate = %v, want %v", inviteCreatedBy, adminID)
	}
	if err := pool.QueryRow(ctx, `SELECT token FROM invites WHERE group_id = $1`, groupID).Scan(&inviteToken); err != nil {
		t.Fatalf("query invite token after rotate: %v", err)
	}
	if inviteToken != "token-2" {
		t.Errorf("stored token after regenerate = %q, want token-2", inviteToken)
	}
	if token, ok, err := groupsStore.GetInvite(ctx, groupID); err != nil || !ok || token != "token-2" {
		t.Errorf("GetInvite(after regenerate) = %q, %v, %v; want token-2, true", token, ok, err)
	}

	// A second row for the same group violates the group_id primary key.
	execFails(t, pool, `
		INSERT INTO invites (group_id, created_by, token)
		VALUES ($1, $2, 'token-dup')
	`, groupID, ownerID)

	// Tokens are unique across groups.
	otherGroupID := uuid.New()
	if err := groupsStore.CreateGroup(ctx, otherGroupID, ownerID, "Other", "", settings, "token-2"); err == nil {
		t.Fatal("CreateGroup() with duplicate token succeeded, want unique violation")
	}
	if _, ok, err := groupsStore.GetMembership(ctx, otherGroupID, ownerID); err != nil || ok {
		t.Errorf("failed CreateGroup left membership behind: ok=%v err=%v", ok, err)
	}
	var otherGroups int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE group_id = $1`, otherGroupID).Scan(&otherGroups); err != nil {
		t.Fatalf("count invites for failed group: %v", err)
	}
	if otherGroups != 0 {
		t.Errorf("invites for failed group = %d, want 0", otherGroups)
	}

	if _, err := groupsStore.JoinByInvite(ctx, initialToken, joinerID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("join with rotated-out token error = %v, want ErrNotFound", err)
	}
	joined, err := groupsStore.JoinByInvite(ctx, "token-2", joinerID)
	if err != nil || joined.ID != groupID || joined.Role != groups.GroupRoleMember {
		t.Fatalf("JoinByInvite() = %+v, %v", joined, err)
	}
	rejoined, err := groupsStore.JoinByInvite(ctx, "token-2", joinerID)
	if err != nil || rejoined.Role != groups.GroupRoleMember {
		t.Errorf("rejoin = %+v, %v", rejoined, err)
	}
	adminJoin, err := groupsStore.JoinByInvite(ctx, "token-2", adminID)
	if err != nil || adminJoin.Role != groups.GroupRoleAdmin {
		t.Errorf("admin join = %+v, %v; want role preserved", adminJoin, err)
	}

	// Disabling deletes the invite row; re-enabling issues a fresh token.
	if err := groupsStore.DisableInvites(ctx, groupID); err != nil {
		t.Fatalf("DisableInvites() error = %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE group_id = $1`, groupID).Scan(&inviteCount); err != nil {
		t.Fatalf("count invites after disable: %v", err)
	}
	if inviteCount != 0 {
		t.Errorf("invite rows after disable = %d, want 0", inviteCount)
	}
	if _, ok, err := groupsStore.GetInvite(ctx, groupID); err != nil || ok {
		t.Errorf("GetInvite(after disable) ok = %v, err = %v; want false, nil", ok, err)
	}
	if _, err := groupsStore.JoinByInvite(ctx, "token-2", memberID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("join with disabled token error = %v, want ErrNotFound", err)
	}
	reenabled, err := groupsStore.EnsureInvite(ctx, groupID, adminID, "token-3", false)
	if err != nil || reenabled != "token-3" {
		t.Fatalf("EnsureInvite(re-enable) = %q, %v; want token-3", reenabled, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE group_id = $1`, groupID).Scan(&inviteCount); err != nil {
		t.Fatalf("count invites after re-enable: %v", err)
	}
	if inviteCount != 1 {
		t.Errorf("invite rows after re-enable = %d, want 1", inviteCount)
	}
	if token, ok, err := groupsStore.GetInvite(ctx, groupID); err != nil || !ok || token != "token-3" {
		t.Errorf("GetInvite(after re-enable) = %q, %v, %v; want token-3, true", token, ok, err)
	}

	// Transfer ownership: demote owner, promote the existing admin.
	if err := groupsStore.TransferOwnership(ctx, groupID, ownerID, adminID); err != nil {
		t.Fatalf("TransferOwnership() error = %v", err)
	}
	oldOwner, ok, err := groupsStore.GetMembership(ctx, groupID, ownerID)
	if err != nil || !ok || oldOwner.Role != policy.RoleAdmin {
		t.Errorf("old owner membership = %+v, %v, %v", oldOwner, ok, err)
	}
	newOwner, ok, err := groupsStore.GetMembership(ctx, groupID, adminID)
	if err != nil || !ok || newOwner.Role != policy.RoleOwner {
		t.Errorf("new owner membership = %+v, %v, %v", newOwner, ok, err)
	}
	if err := groupsStore.TransferOwnership(ctx, groupID, ownerID, joinerID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("transfer from non-owner error = %v, want ErrConflict", err)
	}

	// Soft delete hides everything and removes the invite row.
	if err := groupsStore.SoftDeleteGroup(ctx, groupID, time.Now().UTC()); err != nil {
		t.Fatalf("SoftDeleteGroup() error = %v", err)
	}
	if err := groupsStore.SoftDeleteGroup(ctx, groupID, time.Now().UTC()); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("second delete error = %v, want ErrNotFound", err)
	}
	if _, err := groupsStore.GetGroup(ctx, groupID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("GetGroup(deleted) error = %v, want ErrNotFound", err)
	}
	if listed, err := groupsStore.ListGroupsForUser(ctx, adminID); err != nil || len(listed) != 0 {
		t.Errorf("list after delete = %+v, %v", listed, err)
	}
	if _, ok, err := groupsStore.GetMembership(ctx, groupID, adminID); err != nil || ok {
		t.Errorf("membership on deleted group ok = %v, err = %v", ok, err)
	}
	if _, err := groupsStore.JoinByInvite(ctx, "token-3", memberID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("join on deleted group error = %v, want ErrNotFound", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE group_id = $1`, groupID).Scan(&inviteCount); err != nil {
		t.Fatalf("count invites after delete: %v", err)
	}
	if inviteCount != 0 {
		t.Errorf("invite rows after delete = %d, want 0", inviteCount)
	}
	if _, ok, err := groupsStore.GetInvite(ctx, groupID); err != nil || ok {
		t.Errorf("GetInvite(after delete) ok = %v, err = %v; want false, nil", ok, err)
	}
}
