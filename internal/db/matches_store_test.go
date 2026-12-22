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

	ownerID, adminID, memberID, outsiderID, extraID, strangerID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	avatar := "https://example.com/owner.png"
	execOK(t, pool, `INSERT INTO users (id, name, avatar) VALUES ($1, 'Owner', $2)`, ownerID, avatar)
	for _, id := range []uuid.UUID{adminID, memberID, outsiderID, extraID, strangerID} {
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
			($1, $5, 'owner'),
			($2, $5, 'admin'),
			($3, $5, 'member'),
			($4, $5, 'member'),
			($6, $5, 'member')
	`, ownerID, adminID, memberID, outsiderID, groupID, extraID)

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
	if _, ok, err := matchesStore.GetMembership(ctx, groupID, strangerID); err != nil || ok {
		t.Errorf("GetMembership(stranger) ok = %v, err = %v; want false, nil", ok, err)
	}

	now := time.Date(2026, 12, 21, 10, 0, 0, 123456000, time.UTC)
	groupMatchID := uuid.New()
	groupMatch := matches.Match{
		ID:         groupMatchID,
		GroupID:    &groupID,
		CreatedBy:  ownerID,
		Sport:      matches.SportFoosball,
		Format:     matches.FormatDoubles,
		State:      matches.StateOpen,
		BestOf:     3,
		CreatedAt:  now,
		ShareToken: "group-share-token",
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
	// A duplicate share token is rejected.
	duplicate := groupMatch
	duplicate.ID = uuid.New()
	if err := matchesStore.CreateMatch(ctx, duplicate, creator, createdEvent); !errors.Is(err, service.ErrConflict) {
		t.Errorf("CreateMatch(duplicate token) error = %v, want ErrConflict", err)
	}

	loaded, err := matchesStore.GetMatch(ctx, groupMatchID)
	if err != nil || loaded.ShareToken != "group-share-token" || loaded.BestOf != 3 || loaded.State != matches.StateOpen ||
		!loaded.CreatedAt.Equal(now) || loaded.GroupID == nil || *loaded.GroupID != groupID {
		t.Fatalf("GetMatch() = %+v, %v", loaded, err)
	}
	byToken, err := matchesStore.GetMatchByShareToken(ctx, "group-share-token")
	if err != nil || byToken.ID != groupMatchID {
		t.Fatalf("GetMatchByShareToken() = %+v, %v", byToken, err)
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

	// Join through the store: a non-member cannot claim a slot; members fill
	// both sides, overfilling a side conflicts, and idempotent retries are no-ops.
	joinTime := now.Add(time.Minute)
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: strangerID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("JoinMatch(non-member) error = %v, want ErrForbidden", err)
	}
	joinEventID := uuid.New()
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: memberID, Side: matches.SideA,
		AcceptedAt: joinTime, EventID: joinEventID,
	}); err != nil {
		t.Fatalf("JoinMatch(member) error = %v", err)
	}
	retryEventID := uuid.New()
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: memberID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: retryEventID,
	}); err != nil {
		t.Fatalf("JoinMatch(idempotent) error = %v", err)
	}
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: outsiderID, Side: matches.SideA,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("JoinMatch(full side) error = %v, want ErrConflict", err)
	}
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: adminID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); err != nil {
		t.Fatalf("JoinMatch(admin) error = %v", err)
	}
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: outsiderID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); err != nil {
		t.Fatalf("JoinMatch(outsider) error = %v", err)
	}
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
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

	// Share token rotation invalidates the old token.
	oldToken, err := matchesStore.RotateShareToken(ctx, groupMatchID, "rotated-share-token")
	if err != nil || oldToken != "group-share-token" {
		t.Fatalf("RotateShareToken() = %q, %v; want group-share-token", oldToken, err)
	}
	if _, err := matchesStore.GetMatchByShareToken(ctx, "group-share-token"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("old share token error = %v, want ErrNotFound", err)
	}
	if _, err := matchesStore.RotateShareToken(ctx, uuid.New(), "missing"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("RotateShareToken(unknown) error = %v, want ErrNotFound", err)
	}

	// Mark result pending moves open -> pending with score and event; a second
	// transition conflicts.
	score := matches.Score{Final: []int{2, 1}, Games: [][]int{{11, 9}, {11, 13}, {11, 7}}}
	submittedAt := now.Add(2 * time.Minute)
	submittedEventID := uuid.New()
	if err := matchesStore.MarkResultPending(ctx, matches.ResultTransition{
		MatchID: groupMatchID, UserID: ownerID, Score: score,
		SubmittedAt: submittedAt, EventID: submittedEventID,
	}); err != nil {
		t.Fatalf("MarkResultPending() error = %v", err)
	}
	loaded, err = matchesStore.GetMatch(ctx, groupMatchID)
	if err != nil || loaded.State != matches.StatePending || loaded.SubmittedBy == nil || *loaded.SubmittedBy != ownerID ||
		loaded.SubmittedAt == nil || !loaded.SubmittedAt.Equal(submittedAt) || loaded.Score == nil ||
		len(loaded.Score.Final) != 2 || loaded.Score.Final[0] != 2 || loaded.Score.Final[1] != 1 ||
		len(loaded.Score.Games) != 3 || loaded.Score.Games[2][0] != 11 {
		t.Fatalf("GetMatch(after result) = %+v, %v", loaded, err)
	}
	events, err = matchesStore.ListEvents(ctx, groupMatchID)
	if err != nil || len(events) != 5 || events[4].Type != "submitted" || events[4].ID != submittedEventID {
		t.Fatalf("events after result = %+v, %v", events, err)
	}
	if err := matchesStore.MarkResultPending(ctx, matches.ResultTransition{
		MatchID: groupMatchID, UserID: ownerID, Score: score,
		SubmittedAt: submittedAt, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("second MarkResultPending() error = %v, want ErrConflict", err)
	}
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: groupMatchID, UserID: extraID, Side: matches.SideB,
		AcceptedAt: joinTime, EventID: uuid.New(),
	}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("JoinMatch(pending match) error = %v, want ErrConflict", err)
	}

	// General match: no owning group; participant snapshot is false.
	generalMatchID := uuid.New()
	generalToken := "general-share-token"
	generalMatch := matches.Match{
		ID:         generalMatchID,
		CreatedBy:  outsiderID,
		Sport:      matches.SportTableTennis,
		Format:     matches.FormatSingles,
		State:      matches.StateOpen,
		BestOf:     1,
		CreatedAt:  now.Add(3 * time.Minute),
		ShareToken: generalToken,
	}
	generalCreator := matches.Participant{UserID: outsiderID, Side: matches.SideA, AcceptedAt: &now}
	generalEvent := matches.Event{
		ID:        uuid.New(),
		Type:      "created",
		ActorID:   &outsiderID,
		Data:      json.RawMessage(`{}`),
		CreatedAt: now.Add(3 * time.Minute),
	}
	if err := matchesStore.CreateMatch(ctx, generalMatch, generalCreator, generalEvent); err != nil {
		t.Fatalf("CreateMatch(general) error = %v", err)
	}
	participants, err = matchesStore.ListParticipants(ctx, []uuid.UUID{generalMatchID})
	if err != nil || len(participants[generalMatchID]) != 1 || participants[generalMatchID][0].GroupMemberAtPlay {
		t.Fatalf("general participant snapshot = %+v, %v", participants, err)
	}
	if err := matchesStore.JoinMatch(ctx, matches.JoinInput{
		MatchID: generalMatchID, UserID: ownerID, Side: matches.SideB,
		AcceptedAt: now.Add(4 * time.Minute), EventID: uuid.New(),
	}); err != nil {
		t.Fatalf("JoinMatch(owner general) error = %v", err)
	}
	participants, err = matchesStore.ListParticipants(ctx, []uuid.UUID{generalMatchID})
	if err != nil || len(participants[generalMatchID]) != 2 {
		t.Fatalf("general participants after join = %+v, %v", participants, err)
	}
	for _, participant := range participants[generalMatchID] {
		if participant.GroupMemberAtPlay {
			t.Errorf("general participant %v has group_member_at_play = true", participant.UserID)
		}
	}

	// Group list filters, keyset cursor, and exclusion of general matches.
	page, err := matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 1})
	if err != nil || len(page) != 1 || page[0].ID != groupMatchID {
		t.Fatalf("ListGroupMatches(limit 1) = %+v, %v", page, err)
	}
	page, err = matchesStore.ListGroupMatches(ctx, groupID, matches.ListQuery{Limit: 10})
	if err != nil || len(page) != 1 || page[0].GroupID == nil || *page[0].GroupID != groupID {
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

	// /me matches includes group and general matches for the caller.
	myMatches, err := matchesStore.ListUserMatches(ctx, ownerID, matches.ListQuery{Limit: 10})
	if err != nil || len(myMatches) != 2 || myMatches[0].ID != generalMatchID || myMatches[1].ID != groupMatchID {
		t.Fatalf("ListUserMatches(owner) = %+v, %v", myMatches, err)
	}
	myMatches, err = matchesStore.ListUserMatches(ctx, outsiderID, matches.ListQuery{Limit: 10})
	if err != nil || len(myMatches) != 2 || myMatches[0].ID != generalMatchID || myMatches[1].ID != groupMatchID {
		t.Fatalf("ListUserMatches(outsider) = %+v, %v", myMatches, err)
	}
	myMatches, err = matchesStore.ListUserMatches(ctx, ownerID, matches.ListQuery{Limit: 1})
	if err != nil || len(myMatches) != 1 || myMatches[0].ID != generalMatchID {
		t.Fatalf("ListUserMatches(limit 1) = %+v, %v", myMatches, err)
	}
	generalTime := now.Add(3 * time.Minute)
	myMatches, err = matchesStore.ListUserMatches(ctx, ownerID, matches.ListQuery{Limit: 10, CursorTime: &generalTime, CursorID: &generalMatchID})
	if err != nil || len(myMatches) != 1 || myMatches[0].ID != groupMatchID {
		t.Fatalf("ListUserMatches(cursor) = %+v, %v", myMatches, err)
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

	runTern(t, databaseURL, "last")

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
