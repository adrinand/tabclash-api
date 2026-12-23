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

func TestMatchesLiveUpdatesIntegration(t *testing.T) {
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

	ownerID, memberID, outsiderID := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{ownerID, memberID, outsiderID} {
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

	svc := matches.NewService(store.NewMatchesStore(pool), policy.NewPolicyService(), groups.NewRules(), matches.NewMemoryUpdateBroker(), "https://tabclash.party", matches.Timings{}, nil)
	match, err := svc.CreateGroupMatch(ctx, ownerID, groupID, matches.CreateInput{
		Sport: matches.SportFoosball, Format: matches.FormatSingles,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}

	matchUpdates, unsubscribeMatch, err := svc.SubscribeMatch(ctx, memberID, match.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch() error = %v", err)
	}
	defer unsubscribeMatch()
	publicUpdates, unsubscribePublic, err := svc.SubscribeShare(ctx, match.Share.Token)
	if err != nil {
		t.Fatalf("SubscribeShare() error = %v", err)
	}
	defer unsubscribePublic()

	if _, err := svc.Join(ctx, memberID, match.Share.Token, matches.SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	expectIntegrationUpdate(t, matchUpdates, matches.StateOpen, "")
	expectIntegrationUpdate(t, publicUpdates, matches.StateOpen, "")

	rotated, err := svc.Share(ctx, ownerID, match.ID, true)
	if err != nil {
		t.Fatalf("Share(regenerate) error = %v", err)
	}
	expectIntegrationUpdate(t, matchUpdates, matches.StateOpen, "")
	expectIntegrationUpdate(t, publicUpdates, matches.StateOpen, "")
	expectIntegrationClosed(t, publicUpdates)
	if _, _, err := svc.SubscribeShare(ctx, match.Share.Token); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeShare(old token) error = %v, want ErrNotFound", err)
	}
	newPublic, unsubscribeNewPublic, err := svc.SubscribeShare(ctx, rotated.Token)
	if err != nil {
		t.Fatalf("SubscribeShare(new token) error = %v", err)
	}
	defer unsubscribeNewPublic()

	// Submission is blocked until the global minimum lobby duration elapsed.
	if _, err := svc.SubmitResult(ctx, ownerID, match.ID, matches.ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrMatchTooShort) {
		t.Fatalf("SubmitResult(too soon) error = %v, want ErrMatchTooShort", err)
	}
	execOK(t, pool, `
		UPDATE matches SET created_at = now() - interval '5 minutes' WHERE id = $1
	`, match.ID)
	execOK(t, pool, `
		UPDATE match_participants SET accepted_at = now() - interval '5 minutes' WHERE match_id = $1
	`, match.ID)
	if _, err := svc.SubmitResult(ctx, ownerID, match.ID, matches.ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	for name, updates := range map[string]<-chan matches.Update{"match": matchUpdates, "public": newPublic} {
		update := expectIntegrationUpdate(t, updates, matches.StatePending, matches.UpdateStatusScoreSubmitted)
		if update.Status != matches.UpdateStatusScoreSubmitted {
			t.Errorf("%s terminal update = %+v", name, update)
		}
		expectIntegrationClosed(t, updates)
	}
	if _, _, err := svc.SubscribeMatch(ctx, memberID, match.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeMatch(pending) error = %v, want ErrConflict", err)
	}
	if _, _, err := svc.SubscribeShare(ctx, rotated.Token); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeShare(pending) error = %v, want ErrConflict", err)
	}

	// A fresh open-match stream closes on shutdown.
	second, err := svc.CreateGroupMatch(ctx, ownerID, groupID, matches.CreateInput{
		Sport: matches.SportFoosball, Format: matches.FormatSingles,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch(second) error = %v", err)
	}
	openUpdates, unsubscribeOpen, err := svc.SubscribeMatch(ctx, memberID, second.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(second) error = %v", err)
	}
	defer unsubscribeOpen()
	svc.Shutdown()
	expectIntegrationClosed(t, openUpdates)
}

func expectIntegrationUpdate(t *testing.T, updates <-chan matches.Update, wantState, wantStatus string) matches.Update {
	t.Helper()
	select {
	case update, ok := <-updates:
		if !ok {
			t.Fatal("stream closed, want update")
		}
		if update.State != wantState || update.Status != wantStatus {
			t.Errorf("update = %+v, want state %q status %q", update, wantState, wantStatus)
		}
		return update
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for update state %q", wantState)
		return matches.Update{}
	}
}

func expectIntegrationClosed(t *testing.T, updates <-chan matches.Update) {
	t.Helper()
	select {
	case update, ok := <-updates:
		if ok {
			t.Errorf("received update %+v, want closed stream", update)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for stream close")
	}
}
