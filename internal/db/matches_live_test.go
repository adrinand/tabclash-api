package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	"github.com/adrinand/tabclash-api/internal/store"
)

func TestMatchesLiveUpdatesIntegration(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	broker := newLiveValkeyBroker(t)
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
	execOK(t, pool, `
		INSERT INTO groups (id, created_by, name, settings)
		VALUES ($1, $2, 'Demo Group', $3::jsonb)
	`, groupID, ownerID, string(rawSettings))
	execOK(t, pool, `
		INSERT INTO memberships (user_id, group_id, role) VALUES
			($1, $3, 'owner'),
			($2, $3, 'member')
	`, ownerID, memberID, groupID)

	svc := matches.NewService(
		store.NewMatchesStore(pool),
		policy.NewPolicyService(),
		groups.NewRules(),
		broker,
		nil,
		matches.Timings{},
		nil,
	)
	t.Cleanup(svc.Shutdown)

	makeOldEnough := func(matchID uuid.UUID) {
		t.Helper()
		execOK(t, pool, `UPDATE matches SET created_at = now() - interval '5 minutes' WHERE id = $1`, matchID)
		execOK(t, pool, `UPDATE match_participants SET accepted_at = now() - interval '5 minutes' WHERE match_id = $1`, matchID)
	}

	// Open -> joined -> pending -> disputed -> valid. Every live state can be
	// subscribed, updates carry compact snapshots, and the terminal update is
	// delivered before the stream closes.
	match, err := svc.CreateGroupMatch(ctx, ownerID, groupID, matches.CreateInput{
		Sport: matches.SportFoosball, Format: matches.FormatSingles,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if match.Revision != 1 || match.State != matches.StateOpen {
		t.Fatalf("created match = revision %d state %q; want 1 open", match.Revision, match.State)
	}

	openStream, err := svc.SubscribeMatch(ctx, memberID, []byte("member-open-session"), match.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(open) error = %v", err)
	}
	defer openStream.Unsubscribe()
	assertCompactSnapshot(t, openStream.Initial, matches.StateOpen, 1)

	if _, err := svc.Join(ctx, memberID, match.ID, matches.SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	update := expectStreamUpdate(t, openStream.Updates, matches.StateOpen, 2)
	assertCompactSnapshot(t, update, matches.StateOpen, 2)

	makeOldEnough(match.ID)
	if _, err := svc.SubmitResult(ctx, ownerID, match.ID, matches.ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	update = expectStreamUpdate(t, openStream.Updates, matches.StatePending, 3)
	assertCompactSnapshot(t, update, matches.StatePending, 3)

	pendingStream, err := svc.SubscribeMatch(ctx, memberID, []byte("member-pending-session"), match.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(pending) error = %v", err)
	}
	defer pendingStream.Unsubscribe()
	assertCompactSnapshot(t, pendingStream.Initial, matches.StatePending, 3)

	if _, err := svc.Dispute(ctx, memberID, match.ID, matches.DisputeInput{Reason: "wrong score"}); err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	update = expectStreamUpdate(t, openStream.Updates, matches.StateDisputed, 4)
	assertCompactSnapshot(t, update, matches.StateDisputed, 4)
	update = expectStreamUpdate(t, pendingStream.Updates, matches.StateDisputed, 4)
	assertCompactSnapshot(t, update, matches.StateDisputed, 4)

	disputedStream, err := svc.SubscribeMatch(ctx, ownerID, []byte("owner-disputed-session"), match.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(disputed) error = %v", err)
	}
	defer disputedStream.Unsubscribe()
	initialPayload := assertCompactSnapshot(t, disputedStream.Initial, matches.StateDisputed, 4)
	if dispute, _ := initialPayload["match"].(map[string]any)["has_open_dispute"].(bool); !dispute {
		t.Errorf("disputed initial snapshot has_open_dispute = %v, want true", dispute)
	}

	if _, err := svc.Resolve(ctx, ownerID, match.ID, matches.ResolveInput{Resolution: "valid"}); err != nil {
		t.Fatalf("Resolve(valid) error = %v", err)
	}
	for name, updates := range map[string]<-chan matches.StreamUpdate{
		"open":     openStream.Updates,
		"pending":  pendingStream.Updates,
		"disputed": disputedStream.Updates,
	} {
		terminal := expectStreamUpdate(t, updates, matches.StateValid, 5)
		assertCompactSnapshot(t, terminal, matches.StateValid, 5)
		expectStreamClosed(t, name, updates)
	}
	// Terminal matches reject live subscriptions (the HTTP handler maps this
	// conflict to 409).
	if _, err := svc.SubscribeMatch(ctx, memberID, []byte("terminal-session"), match.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeMatch(valid) error = %v, want ErrConflict", err)
	}

	// Voided matches deliver their terminal snapshot and then reject streams.
	voided, err := svc.CreateGroupMatch(ctx, ownerID, groupID, matches.CreateInput{
		Sport: matches.SportFoosball, Format: matches.FormatSingles,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch(voided) error = %v", err)
	}
	if _, err := svc.Join(ctx, memberID, voided.ID, matches.SideB); err != nil {
		t.Fatalf("Join(voided) error = %v", err)
	}
	makeOldEnough(voided.ID)
	if _, err := svc.SubmitResult(ctx, ownerID, voided.ID, matches.ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(voided) error = %v", err)
	}
	if _, err := svc.Dispute(ctx, memberID, voided.ID, matches.DisputeInput{Reason: "wrong score"}); err != nil {
		t.Fatalf("Dispute(voided) error = %v", err)
	}
	voidStream, err := svc.SubscribeMatch(ctx, memberID, []byte("member-void-session"), voided.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(voided disputed) error = %v", err)
	}
	defer voidStream.Unsubscribe()
	assertCompactSnapshot(t, voidStream.Initial, matches.StateDisputed, 4)
	if _, err := svc.Resolve(ctx, ownerID, voided.ID, matches.ResolveInput{Resolution: "voided"}); err != nil {
		t.Fatalf("Resolve(voided) error = %v", err)
	}
	voidTerminal := expectStreamUpdate(t, voidStream.Updates, matches.StateVoided, 5)
	assertCompactSnapshot(t, voidTerminal, matches.StateVoided, 5)
	expectStreamClosed(t, "voided", voidStream.Updates)
	if _, err := svc.SubscribeMatch(ctx, memberID, []byte("terminal-session"), voided.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeMatch(voided) error = %v, want ErrConflict", err)
	}

	// Expired matches publish a terminal update through the service job path
	// and reject later subscriptions.
	expired, err := svc.CreateGroupMatch(ctx, ownerID, groupID, matches.CreateInput{
		Sport: matches.SportFoosball, Format: matches.FormatSingles,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch(expired) error = %v", err)
	}
	expiredStream, err := svc.SubscribeMatch(ctx, memberID, []byte("member-expired-session"), expired.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(expired open) error = %v", err)
	}
	defer expiredStream.Unsubscribe()
	assertCompactSnapshot(t, expiredStream.Initial, matches.StateOpen, 1)
	if err := svc.ExpireMatch(ctx, expired.ID, time.Now().UTC()); err != nil {
		t.Fatalf("ExpireMatch() error = %v", err)
	}
	expiredTerminal := expectStreamUpdate(t, expiredStream.Updates, matches.StateExpired, 2)
	assertCompactSnapshot(t, expiredTerminal, matches.StateExpired, 2)
	expectStreamClosed(t, "expired", expiredStream.Updates)
	if _, err := svc.SubscribeMatch(ctx, memberID, []byte("terminal-session"), expired.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeMatch(expired) error = %v, want ErrConflict", err)
	}
}

func assertCompactSnapshot(t *testing.T, update matches.StreamUpdate, wantState string, wantRevision int64) map[string]any {
	t.Helper()
	if update.State != wantState || update.Revision != wantRevision {
		t.Errorf("stream update header = state %q revision %d, want %q revision %d",
			update.State, update.Revision, wantState, wantRevision)
	}
	if len(update.JSON) == 0 {
		t.Fatal("stream update JSON is empty")
	}
	raw := string(update.JSON)
	if strings.Contains(strings.ToLower(raw), "share") {
		t.Errorf("stream update leaks share data: %s", raw)
	}
	var payload map[string]any
	if err := json.Unmarshal(update.JSON, &payload); err != nil {
		t.Fatalf("stream update JSON invalid: %v\n%s", err, raw)
	}
	allowedSnapshotFields := map[string]bool{"match_id": true, "state": true, "revision": true, "match": true}
	for key := range payload {
		if !allowedSnapshotFields[key] {
			t.Errorf("snapshot has unexpected top-level field %q", key)
		}
	}
	if payload["state"] != wantState {
		t.Errorf("snapshot state = %v, want %q", payload["state"], wantState)
	}
	if revision, ok := payload["revision"].(float64); !ok || int64(revision) != wantRevision {
		t.Errorf("snapshot revision = %v, want %d", payload["revision"], wantRevision)
	}
	matchPayload, ok := payload["match"].(map[string]any)
	if !ok {
		t.Fatalf("snapshot match = %v, want compact object", payload["match"])
	}
	allowedMatchFields := map[string]bool{
		"score": true, "submitted_by": true, "submitted_at": true,
		"participants": true, "open_slots": true, "has_open_dispute": true, "events": true,
	}
	for key := range matchPayload {
		if !allowedMatchFields[key] {
			t.Errorf("snapshot leaked non-compact match field %q", key)
		}
	}
	eventItems, ok := matchPayload["events"].([]any)
	if !ok {
		t.Fatalf("snapshot events = %v, want array", matchPayload["events"])
	}
	allowedEventFields := map[string]bool{"id": true, "type": true, "actor_id": true, "created_at": true}
	for _, item := range eventItems {
		event, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("snapshot event = %v, want object", item)
		}
		if _, leaked := event["data"]; leaked {
			t.Errorf("snapshot event leaks data: %v", event)
		}
		for key := range event {
			if !allowedEventFields[key] {
				t.Errorf("snapshot event has unexpected field %q", key)
			}
		}
	}
	participantItems, ok := matchPayload["participants"].([]any)
	if !ok {
		t.Fatalf("snapshot participants = %v, want array", matchPayload["participants"])
	}
	allowedParticipantFields := map[string]bool{"user_id": true, "name": true, "side": true}
	for _, item := range participantItems {
		participant, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("snapshot participant = %v, want object", item)
		}
		for key := range participant {
			if !allowedParticipantFields[key] {
				t.Errorf("snapshot participant has unexpected field %q", key)
			}
		}
	}
	return payload
}

func expectStreamUpdate(t *testing.T, updates <-chan matches.StreamUpdate, wantState string, wantRevision int64) matches.StreamUpdate {
	t.Helper()
	select {
	case update, ok := <-updates:
		if !ok {
			t.Fatalf("stream closed, want update state %q revision %d", wantState, wantRevision)
		}
		if update.State != wantState || update.Revision != wantRevision {
			t.Errorf("stream update = state %q revision %d, want %q revision %d",
				update.State, update.Revision, wantState, wantRevision)
		}
		return update
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for update state %q revision %d", wantState, wantRevision)
		return matches.StreamUpdate{}
	}
}

func expectStreamClosed(t *testing.T, name string, updates <-chan matches.StreamUpdate) {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case update, ok := <-updates:
			if !ok {
				return
			}
			t.Errorf("%s stream received extra update %+v before close", name, update)
		case <-timeout:
			t.Fatalf("%s stream timed out waiting for close", name)
		}
	}
}
