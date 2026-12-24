package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	"github.com/adrinand/tabclash-api/internal/store"
)

func assertMutationResult(t *testing.T, got matches.MutationResult, wantChanged bool, wantRevision int64, wantState string) {
	t.Helper()
	if got.Changed != wantChanged || got.Revision != wantRevision || got.State != wantState {
		t.Errorf("mutation result = %+v, want changed=%v revision=%d state=%q",
			got, wantChanged, wantRevision, wantState)
	}
}

func TestMatchesStoreListGroupManagers(t *testing.T) {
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

	ownerID, adminID, memberID := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{ownerID, adminID, memberID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Player')`, id)
	}
	groupID := uuid.New()
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Demo Group')`, groupID, ownerID)
	execOK(t, pool, `
		INSERT INTO memberships (user_id, group_id, role) VALUES
			($1, $4, 'owner'),
			($2, $4, 'admin'),
			($3, $4, 'member')
	`, ownerID, adminID, memberID, groupID)
	matchesStore := store.NewMatchesStore(pool)
	managers, err := matchesStore.ListGroupManagers(ctx, groupID)
	if err != nil {
		t.Fatalf("ListGroupManagers() error = %v", err)
	}
	if len(managers) != 2 || managers[0].UserID != ownerID || managers[0].Role != policy.RoleOwner ||
		managers[1].UserID != adminID || managers[1].Role != policy.RoleAdmin {
		t.Fatalf("ListGroupManagers() = %+v, want owner %v then admin %v", managers, ownerID, adminID)
	}

	// Live role changes are reflected: demoted admin leaves the roster, while a
	// promoted member enters it.
	execOK(t, pool, `UPDATE memberships SET role = 'member' WHERE group_id = $1 AND user_id = $2`, groupID, adminID)
	execOK(t, pool, `UPDATE memberships SET role = 'admin' WHERE group_id = $1 AND user_id = $2`, groupID, memberID)
	managers, err = matchesStore.ListGroupManagers(ctx, groupID)
	if err != nil {
		t.Fatalf("ListGroupManagers(role change) error = %v", err)
	}
	if len(managers) != 2 || managers[0].UserID != ownerID || managers[1].UserID != memberID {
		t.Fatalf("ListGroupManagers(role change) = %+v, want owner %v and admin %v", managers, ownerID, memberID)
	}

	// Deleted users do not count as current managers.
	execOK(t, pool, `UPDATE users SET deleted_at = now() WHERE id = $1`, memberID)
	managers, err = matchesStore.ListGroupManagers(ctx, groupID)
	if err != nil || len(managers) != 1 || managers[0].UserID != ownerID || managers[0].Role != policy.RoleOwner {
		t.Fatalf("ListGroupManagers(deleted admin) = %+v, %v; want only owner", managers, err)
	}

	// Soft-deleted groups have no live manager roster.
	execOK(t, pool, `UPDATE groups SET deleted_at = now() WHERE id = $1`, groupID)
	managers, err = matchesStore.ListGroupManagers(ctx, groupID)
	if err != nil || len(managers) != 0 {
		t.Fatalf("ListGroupManagers(deleted group) = %+v, %v; want empty, nil", managers, err)
	}
}

func TestMatchesStoreLifecycle(t *testing.T) {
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

	ownerID, adminID, memberID, outsiderID, extraID, strangerID, removedID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	avatar := "https://example.com/owner.png"
	execOK(t, pool, `INSERT INTO users (id, name, avatar) VALUES ($1, 'Owner', $2)`, ownerID, avatar)
	for _, id := range []uuid.UUID{adminID, memberID, outsiderID, extraID, strangerID, removedID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Player')`, id)
	}

	groupID := uuid.New()
	settings := groups.GroupSettings{
		Sports: map[string]groups.SportSettings{
			groups.SportFoosball:    {Enabled: true, BestOf: groups.BestOf{Fixed: true, Value: 3}},
			groups.SportTableTennis: {Enabled: true},
		},
		MatchCreation: groups.MatchCreationAdmins,
		InvitePolicy:  groups.InvitePolicyAdmins,
	}
	rawSettings, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	execOK(t, pool, `
		INSERT INTO groups (id, created_by, name, description, settings)
		VALUES ($1, $2, 'Demo Group', '', $3::jsonb)
	`, groupID, ownerID, string(rawSettings))
	execOK(t, pool, `
		INSERT INTO memberships (user_id, group_id, role) VALUES
			($1, $6, 'owner'),
			($2, $6, 'admin'),
			($3, $6, 'member'),
			($4, $6, 'member'),
			($5, $6, 'member'),
			($7, $6, 'member')
	`, ownerID, adminID, memberID, outsiderID, extraID, groupID, removedID)
	// removedID is a former member whose membership was revoked.
	execOK(t, pool, `DELETE FROM memberships WHERE group_id = $1 AND user_id = $2`, groupID, removedID)

	matchesStore := store.NewMatchesStore(pool)

	groupContext, err := matchesStore.GetGroupContext(ctx, groupID)
	if err != nil || groupContext.Name != "Demo Group" ||
		groupContext.Settings.MatchCreation != groups.MatchCreationAdmins {
		t.Fatalf("GetGroupContext() = %+v, %v", groupContext, err)
	}
	if _, err := matchesStore.GetGroupContext(ctx, uuid.New()); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("GetGroupContext(unknown) error = %v, want ErrNotFound", err)
	}
	if membership, ok, err := matchesStore.GetMembership(ctx, groupID, memberID); err != nil || !ok || membership.Role != policy.RoleMember {
		t.Errorf("GetMembership(member) = %+v, %v, %v", membership, ok, err)
	}
	if _, ok, err := matchesStore.GetMembership(ctx, groupID, removedID); err != nil || ok {
		t.Errorf("GetMembership(removed) ok = %v, err = %v; want false, nil", ok, err)
	}
	if _, ok, err := matchesStore.GetMembership(ctx, groupID, strangerID); err != nil || ok {
		t.Errorf("GetMembership(stranger) ok = %v, err = %v; want false, nil", ok, err)
	}

	now := time.Date(2026, 12, 21, 10, 0, 0, 123456000, time.UTC)
	groupMatchID := uuid.New()
	groupMatch := matches.Match{
		ID:        groupMatchID,
		GroupID:   groupID,
		CreatedBy: ownerID,
		Sport:     matches.SportFoosball,
		Format:    matches.FormatDoubles,
		State:     matches.StateOpen,
		BestOf:    3,
		CreatedAt: now,
	}
	creator := matches.Participant{UserID: ownerID, Side: matches.SideA, AcceptedAt: &now}
	createdEvent := matches.Event{
		ID:        uuid.New(),
		Type:      "created",
		ActorID:   &ownerID,
		Data:      json.RawMessage(`{}`),
		CreatedAt: now,
	}
	if err := matchesStore.CreateMatch(ctx, groupMatch, creator, createdEvent); err != nil {
		t.Fatalf("CreateMatch(group) error = %v", err)
	}
	// A duplicate match id is rejected.
	if err := matchesStore.CreateMatch(ctx, groupMatch, creator, createdEvent); !errors.Is(err, service.ErrConflict) {
		t.Errorf("CreateMatch(duplicate id) error = %v, want ErrConflict", err)
	}

	loaded, err := matchesStore.GetMatch(ctx, groupMatchID)
	if err != nil || loaded.BestOf != 3 || loaded.State != matches.StateOpen ||
		loaded.Revision != 1 || !loaded.CreatedAt.Equal(now) || loaded.GroupID != groupID {
		t.Fatalf("GetMatch() = %+v, %v", loaded, err)
	}
	if _, err := matchesStore.GetMatch(ctx, uuid.New()); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("GetMatch(unknown) error = %v, want ErrNotFound", err)
	}

	participants, err := matchesStore.ListParticipants(ctx, []uuid.UUID{groupMatchID})
	if err != nil {
		t.Fatalf("ListParticipants() error = %v", err)
	}
	items := participants[groupMatchID]
	if len(items) != 1 || items[0].UserID != ownerID || items[0].Name != "Owner" ||
		items[0].Avatar == nil || *items[0].Avatar != avatar || items[0].Side != matches.SideA ||
		items[0].AcceptedAt == nil || !items[0].AcceptedAt.Equal(now) || !items[0].GroupMemberAtPlay {
		t.Fatalf("participants = %+v", items)
	}

	events, err := matchesStore.ListEvents(ctx, groupMatchID)
	if err != nil || len(events) != 1 || events[0].Type != "created" || events[0].ActorID == nil || *events[0].ActorID != ownerID ||
		string(events[0].Data) != "{}" {
		t.Fatalf("ListEvents(created) = %+v, %v", events, err)
	}

	// Join through the store: removed members and strangers get ErrNotFound;
	// members fill both sides, overfilling a side conflicts, and idempotent
	// retries are no-ops that keep the revision.
	joinTime := now.Add(time.Minute)
	if _, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: strangerID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("JoinMatch(stranger) error = %v, want ErrNotFound", err)
	}
	if _, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: removedID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("JoinMatch(removed member) error = %v, want ErrNotFound", err)
	}
	joinEventID := uuid.New()
	joinResult, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: memberID, Side: matches.SideA,
		AcceptedAt: joinTime, EventID: joinEventID,
	})
	if err != nil {
		t.Fatalf("JoinMatch(member) error = %v", err)
	}
	assertMutationResult(t, joinResult, true, 2, matches.StateOpen)
	retryEventID := uuid.New()
	retryResult, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: memberID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: retryEventID,
	})
	if err != nil {
		t.Fatalf("JoinMatch(idempotent) error = %v", err)
	}
	assertMutationResult(t, retryResult, false, 2, matches.StateOpen)
	if _, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: outsiderID, Side: matches.SideA,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("JoinMatch(full side) error = %v, want ErrConflict", err)
	}
	adminResult, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: adminID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("JoinMatch(admin) error = %v", err)
	}
	assertMutationResult(t, adminResult, true, 3, matches.StateOpen)
	outsiderResult, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: outsiderID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("JoinMatch(outsider) error = %v", err)
	}
	assertMutationResult(t, outsiderResult, true, 4, matches.StateOpen)
	if _, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: extraID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("JoinMatch(full match) error = %v, want ErrConflict", err)
	}
	participants, err = matchesStore.ListParticipants(ctx, []uuid.UUID{groupMatchID})
	if err != nil || len(participants[groupMatchID]) != 4 {
		t.Fatalf("participants after joins = %+v, %v", participants, err)
	}
	events, err = matchesStore.ListEvents(ctx, groupMatchID)
	if err != nil || len(events) != 4 {
		t.Fatalf("events after joins = %+v, %v", events, err)
	}
	for _, index := range []int{1, 2, 3} {
		if events[index].Type != "joined" {
			t.Errorf("event %d type = %q, want joined", index, events[index].Type)
		}
	}
	foundJoinEvent := false
	for _, event := range events {
		if event.ID == joinEventID {
			foundJoinEvent = true
		}
		if event.ID == retryEventID {
			t.Error("idempotent join retry inserted an event")
		}
	}
	if !foundJoinEvent {
		t.Errorf("join event %v missing from timeline", joinEventID)
	}
	loaded, err = matchesStore.GetMatch(ctx, groupMatchID)
	if err != nil || loaded.Revision != 4 {
		t.Fatalf("GetMatch(after joins) revision = %d, err = %v; want 4", loaded.Revision, err)
	}

	// Mark result pending moves open -> pending with score and event; a second
	// transition conflicts and does not bump the revision.
	score := matches.Score{Final: []int{2, 1}, Games: [][]int{{11, 9}, {11, 13}, {11, 7}}}
	submittedAt := now.Add(2 * time.Minute)
	submittedEventID := uuid.New()
	pendingResult, err := matchesStore.MarkResultPending(ctx, matches.ResultTransition{
		MatchID: groupMatchID, UserID: ownerID, Score: score,
		SubmittedAt: submittedAt, EventID: submittedEventID,
	})
	if err != nil {
		t.Fatalf("MarkResultPending() error = %v", err)
	}
	assertMutationResult(t, pendingResult, true, 5, matches.StatePending)
	loaded, err = matchesStore.GetMatch(ctx, groupMatchID)
	if err != nil || loaded.State != matches.StatePending || loaded.Revision != 5 || loaded.SubmittedBy == nil || *loaded.SubmittedBy != ownerID ||
		loaded.SubmittedAt == nil || !loaded.SubmittedAt.Equal(submittedAt) || loaded.Score == nil ||
		len(loaded.Score.Final) != 2 || loaded.Score.Final[0] != 2 || loaded.Score.Final[1] != 1 ||
		len(loaded.Score.Games) != 3 || loaded.Score.Games[2][0] != 11 {
		t.Fatalf("GetMatch(after result) = %+v, %v", loaded, err)
	}
	events, err = matchesStore.ListEvents(ctx, groupMatchID)
	if err != nil || len(events) != 5 || events[4].Type != "submitted" || events[4].ID != submittedEventID {
		t.Fatalf("events after result = %+v, %v", events, err)
	}
	if _, err := matchesStore.MarkResultPending(ctx, matches.ResultTransition{
		MatchID: groupMatchID, UserID: ownerID, Score: score,
		SubmittedAt: submittedAt, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("second MarkResultPending() error = %v, want ErrConflict", err)
	}
	if _, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: extraID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("JoinMatch(pending match) error = %v, want ErrConflict", err)
	}
	loaded, err = matchesStore.GetMatch(ctx, groupMatchID)
	if err != nil || loaded.Revision != 5 || loaded.State != matches.StatePending {
		t.Fatalf("revision changed after rejected mutations: %+v, %v", loaded, err)
	}

	// Group list filters and keyset cursor.
	page, err := matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 1})
	if err != nil || len(page) != 1 || page[0].ID != groupMatchID || page[0].Revision != 5 {
		t.Fatalf("ListGroupMatches(limit 1) = %+v, %v", page, err)
	}
	page, err = matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 10})
	if err != nil || len(page) != 1 || page[0].GroupID != groupID {
		t.Fatalf("ListGroupMatches() = %+v, %v", page, err)
	}
	page, err = matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 10, Sport: matches.SportTableTennis})
	if err != nil || len(page) != 0 {
		t.Fatalf("ListGroupMatches(table_tennis) = %+v, %v, want empty", page, err)
	}
	page, err = matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 10, Player: &extraID})
	if err != nil || len(page) != 0 {
		t.Fatalf("ListGroupMatches(player extra) = %+v, %v, want empty", page, err)
	}
	page, err = matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 10, Player: &memberID, State: matches.StatePending})
	if err != nil || len(page) != 1 {
		t.Fatalf("ListGroupMatches(member, pending) = %+v, %v", page, err)
	}
	cursorTime := now
	page, err = matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 10, CursorTime: &cursorTime, CursorID: &groupMatchID})
	if err != nil || len(page) != 0 {
		t.Fatalf("ListGroupMatches(cursor past match) = %+v, %v, want empty", page, err)
	}

	// /me matches includes group matches for the caller only while they are a
	// current member of a live group.
	myMatches, err := matchesStore.ListUserMatches(ctx, ownerID, matches.ListQuery{Limit: 10})
	if err != nil || len(myMatches) != 1 || myMatches[0].ID != groupMatchID {
		t.Fatalf("ListUserMatches(owner) = %+v, %v", myMatches, err)
	}
	myMatches, err = matchesStore.ListUserMatches(ctx, outsiderID, matches.ListQuery{Limit: 10})
	if err != nil || len(myMatches) != 1 || myMatches[0].ID != groupMatchID {
		t.Fatalf("ListUserMatches(outsider) = %+v, %v", myMatches, err)
	}
	myMatches, err = matchesStore.ListUserMatches(ctx, memberID, matches.ListQuery{Limit: 1})
	if err != nil || len(myMatches) != 1 || myMatches[0].ID != groupMatchID {
		t.Fatalf("ListUserMatches(member) = %+v, %v", myMatches, err)
	}
	futureTime := now.Add(3 * time.Minute)
	myMatches, err = matchesStore.ListUserMatches(ctx, ownerID, matches.ListQuery{Limit: 10, CursorTime: &futureTime, CursorID: &groupMatchID})
	if err != nil || len(myMatches) != 1 || myMatches[0].ID != groupMatchID {
		t.Fatalf("ListUserMatches(cursor) = %+v, %v", myMatches, err)
	}
	// A removed member no longer sees matches from that group.
	execOK(t, pool, `DELETE FROM memberships WHERE group_id = $1 AND user_id = $2`, groupID, outsiderID)
	myMatches, err = matchesStore.ListUserMatches(ctx, outsiderID, matches.ListQuery{Limit: 10})
	if err != nil || len(myMatches) != 0 {
		t.Fatalf("ListUserMatches(removed member) = %+v, %v, want empty", myMatches, err)
	}
	// A soft-deleted group's matches are hidden from /me lists too.
	execOK(t, pool, `UPDATE groups SET deleted_at = now() WHERE id = $1`, groupID)
	myMatches, err = matchesStore.ListUserMatches(ctx, ownerID, matches.ListQuery{Limit: 10})
	if err != nil || len(myMatches) != 0 {
		t.Fatalf("ListUserMatches(deleted group) = %+v, %v, want empty", myMatches, err)
	}
}

func TestMatchMutationRevisionsAndIdempotency(t *testing.T) {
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

	ownerID, memberID := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{ownerID, memberID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Player')`, id)
	}
	groupID := uuid.New()
	rawSettings, err := json.Marshal(groups.DefaultSettings())
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	execOK(t, pool, `INSERT INTO groups (id, created_by, name, settings) VALUES ($1, $2, 'Revision Group', $3::jsonb)`, groupID, ownerID, string(rawSettings))
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $3, 'owner'), ($2, $3, 'member')`, ownerID, memberID, groupID)

	matchesStore := store.NewMatchesStore(pool)
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)

	createMatch := func() uuid.UUID {
		t.Helper()
		id := uuid.New()
		match := matches.Match{
			ID:        id,
			GroupID:   groupID,
			CreatedBy: ownerID,
			Sport:     matches.SportFoosball,
			Format:    matches.FormatSingles,
			State:     matches.StateOpen,
			BestOf:    1,
			CreatedAt: now,
		}
		creator := matches.Participant{UserID: ownerID, Side: matches.SideA, AcceptedAt: &now}
		event := matches.Event{ID: uuid.New(), Type: "created", ActorID: &ownerID, Data: json.RawMessage(`{}`), CreatedAt: now}
		if err := matchesStore.CreateMatch(ctx, match, creator, event); err != nil {
			t.Fatalf("CreateMatch() error = %v", err)
		}
		loaded, err := matchesStore.GetMatch(ctx, id)
		if err != nil || loaded.Revision != 1 || loaded.State != matches.StateOpen {
			t.Fatalf("created match = %+v, %v; want revision 1 open", loaded, err)
		}
		return id
	}
	join := func(matchID uuid.UUID, wantRevision int64) matches.MutationResult {
		t.Helper()
		result, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
			MatchID: matchID, UserID: memberID, Side: matches.SideB, AcceptedAt: now.Add(time.Minute), EventID: uuid.New(),
		})
		if err != nil {
			t.Fatalf("JoinMatch() error = %v", err)
		}
		assertMutationResult(t, result, true, wantRevision, matches.StateOpen)
		return result
	}
	submit := func(matchID uuid.UUID, wantRevision int64) {
		t.Helper()
		result, err := matchesStore.MarkResultPending(ctx, matches.ResultTransition{
			MatchID: matchID, UserID: ownerID, Score: matches.Score{Final: []int{10, 7}},
			SubmittedAt: now.Add(2 * time.Minute), EventID: uuid.New(), AutoValidateAt: now.Add(24 * time.Hour),
		})
		if err != nil {
			t.Fatalf("MarkResultPending() error = %v", err)
		}
		assertMutationResult(t, result, true, wantRevision, matches.StatePending)
	}
	getMatch := func(matchID uuid.UUID) matches.Match {
		t.Helper()
		match, err := matchesStore.GetMatch(ctx, matchID)
		if err != nil {
			t.Fatalf("GetMatch() error = %v", err)
		}
		return match
	}

	// Join retry and duplicate result/confirm actions do not bump revisions.
	confirmedID := createMatch()
	join(confirmedID, 2)
	retry, err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: confirmedID, UserID: memberID, Side: matches.SideB, AcceptedAt: now.Add(time.Minute), EventID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("JoinMatch(retry) error = %v", err)
	}
	assertMutationResult(t, retry, false, 2, matches.StateOpen)
	submit(confirmedID, 3)
	if _, err := matchesStore.MarkResultPending(ctx, matches.ResultTransition{
		MatchID: confirmedID, UserID: ownerID, Score: matches.Score{Final: []int{10, 7}},
		SubmittedAt: now.Add(2 * time.Minute), EventID: uuid.New(), AutoValidateAt: now.Add(24 * time.Hour),
	}); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("repeat MarkResultPending() error = %v, want ErrConflict", err)
	}
	if got := getMatch(confirmedID); got.Revision != 3 || got.State != matches.StatePending {
		t.Fatalf("revision after rejected MarkResultPending = %+v", got)
	}
	confirmed, err := matchesStore.ConfirmResult(ctx, matches.ConfirmTransition{
		MatchID: confirmedID, UserID: memberID, ConfirmedAt: now.Add(3 * time.Minute), EventID: uuid.New(), Friendly: false,
	})
	if err != nil {
		t.Fatalf("ConfirmResult() error = %v", err)
	}
	assertMutationResult(t, confirmed, true, 4, matches.StateValid)
	if _, err := matchesStore.ConfirmResult(ctx, matches.ConfirmTransition{
		MatchID: confirmedID, UserID: memberID, ConfirmedAt: now.Add(3 * time.Minute), EventID: uuid.New(), Friendly: false,
	}); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("repeat ConfirmResult() error = %v, want ErrConflict", err)
	}
	if got := getMatch(confirmedID); got.Revision != 4 || got.State != matches.StateValid {
		t.Fatalf("match after confirm = %+v, want revision 4 valid", got)
	}

	// Dispute is idempotent for its opener; resolve bumps once and is terminal.
	resolvedID := createMatch()
	join(resolvedID, 2)
	submit(resolvedID, 3)
	dispute, disputed, err := matchesStore.CreateDispute(ctx, matches.DisputeTransition{
		MatchID: resolvedID, UserID: memberID, Reason: "wrong score", CreatedAt: now.Add(3 * time.Minute),
		EventID: uuid.New(), DisputeID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("CreateDispute() error = %v", err)
	}
	assertMutationResult(t, disputed, true, 4, matches.StateDisputed)
	if dispute.Status != matches.DisputeStatusOpen || dispute.OpenedBy != memberID {
		t.Errorf("created dispute = %+v", dispute)
	}
	// Repeating the dispute by the same opener is idempotent at the store
	// level too, keeping the existing dispute and revision.
	repeatDispute, repeatResult, err := matchesStore.CreateDispute(ctx, matches.DisputeTransition{
		MatchID: resolvedID, UserID: memberID, Reason: "different text", CreatedAt: now.Add(4 * time.Minute),
		EventID: uuid.New(), DisputeID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("repeat CreateDispute() error = %v", err)
	}
	assertMutationResult(t, repeatResult, false, 4, matches.StateDisputed)
	if repeatDispute.ID != dispute.ID || repeatDispute.Reason != "wrong score" {
		t.Errorf("repeated dispute = %+v, want original %+v", repeatDispute, dispute)
	}
	if got := getMatch(resolvedID); got.Revision != 4 || got.State != matches.StateDisputed {
		t.Fatalf("match after repeated dispute = %+v, want revision 4 disputed", got)
	}
	resolved, err := matchesStore.ResolveMatch(ctx, matches.ResolveTransition{
		MatchID: resolvedID, ActorID: ownerID, Resolution: matches.DisputeResolutionValid,
		Now: now.Add(5 * time.Minute), EventID: uuid.New(), AuditID: uuid.New(), Friendly: false,
	})
	if err != nil {
		t.Fatalf("ResolveMatch() error = %v", err)
	}
	assertMutationResult(t, resolved, true, 5, matches.StateValid)
	if _, err := matchesStore.ResolveMatch(ctx, matches.ResolveTransition{
		MatchID: resolvedID, ActorID: ownerID, Resolution: matches.DisputeResolutionVoided,
		Now: now.Add(6 * time.Minute), EventID: uuid.New(), AuditID: uuid.New(), Friendly: false,
	}); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("repeat ResolveMatch() error = %v, want ErrConflict", err)
	}
	if got := getMatch(resolvedID); got.Revision != 5 || got.State != matches.StateValid {
		t.Fatalf("match after resolve = %+v, want revision 5 valid", got)
	}

	// Edits bump the revision each time; a finalizing edit is terminal.
	editedID := createMatch()
	join(editedID, 2)
	submit(editedID, 3)
	editedScore := matches.Score{Final: []int{7, 10}}
	edited, err := matchesStore.EditMatch(ctx, matches.EditTransition{
		MatchID: editedID, ActorID: ownerID, Score: &editedScore,
		Now: now.Add(3 * time.Minute), EventID: uuid.New(), AuditID: uuid.New(), Friendly: false,
	})
	if err != nil {
		t.Fatalf("EditMatch(score) error = %v", err)
	}
	assertMutationResult(t, edited, true, 4, matches.StatePending)
	finalState := matches.StateValid
	finalized, err := matchesStore.EditMatch(ctx, matches.EditTransition{
		MatchID: editedID, ActorID: ownerID, State: &finalState,
		Now: now.Add(4 * time.Minute), EventID: uuid.New(), AuditID: uuid.New(), Friendly: false,
	})
	if err != nil {
		t.Fatalf("EditMatch(finalize) error = %v", err)
	}
	assertMutationResult(t, finalized, true, 5, matches.StateValid)
	if _, err := matchesStore.EditMatch(ctx, matches.EditTransition{
		MatchID: editedID, ActorID: ownerID, State: &finalState,
		Now: now.Add(5 * time.Minute), EventID: uuid.New(), AuditID: uuid.New(), Friendly: false,
	}); !errors.Is(err, service.ErrConflict) {
		t.Fatalf("repeat EditMatch() error = %v, want ErrConflict", err)
	}
	if got := getMatch(editedID); got.Revision != 5 || got.State != matches.StateValid {
		t.Fatalf("match after edit = %+v, want revision 5 valid", got)
	}

	// Expiry bumps once for open matches and is a no-op for repeats or
	// non-open states.
	expiredID := createMatch()
	expired, err := matchesStore.ExpireMatch(ctx, expiredID, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("ExpireMatch() error = %v", err)
	}
	assertMutationResult(t, expired, true, 2, matches.StateExpired)
	expiredRetry, err := matchesStore.ExpireMatch(ctx, expiredID, now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("ExpireMatch(replay) error = %v", err)
	}
	assertMutationResult(t, expiredRetry, false, 2, matches.StateExpired)
	if got := getMatch(expiredID); got.Revision != 2 || got.State != matches.StateExpired {
		t.Fatalf("expired match = %+v, want revision 2 expired", got)
	}
	pendingExpiryID := createMatch()
	join(pendingExpiryID, 2)
	submit(pendingExpiryID, 3)
	pendingExpiry, err := matchesStore.ExpireMatch(ctx, pendingExpiryID, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("ExpireMatch(pending) error = %v", err)
	}
	assertMutationResult(t, pendingExpiry, false, 3, matches.StatePending)
	if got := getMatch(pendingExpiryID); got.Revision != 3 || got.State != matches.StatePending {
		t.Fatalf("pending expiry no-op = %+v, want revision 3 pending", got)
	}

	// Auto-validation bumps once for pending matches and ignores repeats and
	// disputed matches.
	autoID := createMatch()
	join(autoID, 2)
	submit(autoID, 3)
	autoValidated, err := matchesStore.AutoValidateMatch(ctx, autoID, now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("AutoValidateMatch() error = %v", err)
	}
	assertMutationResult(t, autoValidated, true, 4, matches.StateValid)
	autoRetry, err := matchesStore.AutoValidateMatch(ctx, autoID, now.Add(25*time.Hour))
	if err != nil {
		t.Fatalf("AutoValidateMatch(replay) error = %v", err)
	}
	assertMutationResult(t, autoRetry, false, 4, matches.StateValid)
	if got := getMatch(autoID); got.Revision != 4 || got.State != matches.StateValid {
		t.Fatalf("auto-validated match = %+v, want revision 4 valid", got)
	}
	disputedAutoID := createMatch()
	join(disputedAutoID, 2)
	submit(disputedAutoID, 3)
	if _, disputeResult, err := matchesStore.CreateDispute(ctx, matches.DisputeTransition{
		MatchID: disputedAutoID, UserID: memberID, Reason: "wrong score", CreatedAt: now.Add(3 * time.Minute),
		EventID: uuid.New(), DisputeID: uuid.New(),
	}); err != nil {
		t.Fatalf("CreateDispute(auto) error = %v", err)
	} else {
		assertMutationResult(t, disputeResult, true, 4, matches.StateDisputed)
	}
	disputedAuto, err := matchesStore.AutoValidateMatch(ctx, disputedAutoID, now.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("AutoValidateMatch(disputed) error = %v", err)
	}
	assertMutationResult(t, disputedAuto, false, 4, matches.StateDisputed)
	if got := getMatch(disputedAutoID); got.Revision != 4 || got.State != matches.StateDisputed {
		t.Fatalf("disputed auto-validate no-op = %+v, want revision 4 disputed", got)
	}
}

func TestLobbyMigrationBackfillsShareTokensAndDropsGuests(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "0")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})
	runTern(t, databaseURL, "5")

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	userID := uuid.NewString()
	groupID := uuid.NewString()
	matchID := uuid.NewString()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Legacy')`, userID)
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Pre-lobby Group')`, groupID, userID)
	execOK(t, pool, `
		INSERT INTO matches (id, group_id, created_by, sport, format, best_of)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1)
	`, matchID, groupID, userID)
	execOK(t, pool, `
		INSERT INTO match_participants (match_id, user_id, side, is_guest, group_member_at_play)
		VALUES ($1, $2, 'A', false, true)
	`, matchID, userID)

	// Migration 006 backfills share tokens and drops the guest column. Later
	// migrations drop share_token again, so stop at 6 to test that step.
	runTern(t, databaseURL, "6")

	var shareToken string
	if err := pool.QueryRow(ctx, `SELECT share_token FROM matches WHERE id = $1`, matchID).Scan(&shareToken); err != nil {
		t.Fatalf("query backfilled share_token: %v", err)
	}
	if shareToken == "" {
		t.Error("backfilled share_token is empty")
	}

	var isGuestColumns int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'match_participants' AND column_name = 'is_guest'
	`).Scan(&isGuestColumns); err != nil {
		t.Fatalf("query is_guest column: %v", err)
	}
	if isGuestColumns != 0 {
		t.Errorf("is_guest column still present after migration")
	}
}

func TestMatchRevisionMigrationDropsShareToken(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "0")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})
	runTern(t, databaseURL, "7")

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	userID, groupID, matchID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Legacy')`, userID)
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Legacy Group')`, groupID, userID)
	execOK(t, pool, `
		INSERT INTO matches (id, group_id, created_by, sport, format, best_of, share_token)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1, 'legacy-share-token')
	`, matchID, groupID, userID)

	runTern(t, databaseURL, "last")

	var revision int64
	if err := pool.QueryRow(ctx, `SELECT revision FROM matches WHERE id = $1`, matchID).Scan(&revision); err != nil {
		t.Fatalf("query backfilled revision: %v", err)
	}
	if revision != 1 {
		t.Errorf("backfilled revision = %d, want 1", revision)
	}
	var shareTokenColumns int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'matches' AND column_name = 'share_token'
	`).Scan(&shareTokenColumns); err != nil {
		t.Fatalf("query share_token column: %v", err)
	}
	if shareTokenColumns != 0 {
		t.Errorf("share_token column still present after migration 008")
	}
	var shareTokenConstraints int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'public.matches'::regclass
		  AND conname IN ('matches_share_token_key', 'matches_share_token_nonempty_check')
	`).Scan(&shareTokenConstraints); err != nil {
		t.Fatalf("query share_token constraints: %v", err)
	}
	if shareTokenConstraints != 0 {
		t.Errorf("share_token constraints still present after migration 008: %d", shareTokenConstraints)
	}
	execFails(t, pool, `UPDATE matches SET revision = 0 WHERE id = $1`, matchID)
	execOK(t, pool, `UPDATE matches SET revision = 2 WHERE id = $1`, matchID)
}
