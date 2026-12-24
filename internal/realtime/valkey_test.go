package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/valkey-io/valkey-go"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/matches"
)

func testValkeyURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("TEST_VALKEY_URL")
	if url == "" {
		t.Skip("TEST_VALKEY_URL not set")
	}
	return url
}

func newTestBroker(t *testing.T, maxPerMatch, maxPerUser int) *ValkeyBroker {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := testValkeyURL(t)
	broker, err := NewValkeyBroker(context.Background(), Config{
		URL:                url,
		MaxStreamsPerMatch: maxPerMatch,
		MaxStreamsPerUser:  maxPerUser,
		Logger:             slog.New(slog.NewTextHandler(testLogWriter{}, nil)),
	})
	if err != nil {
		t.Fatalf("NewValkeyBroker() error = %v", err)
	}
	if err := broker.WaitReady(ctx); err != nil {
		broker.CloseAll()
		t.Fatalf("WaitReady() error = %v", err)
	}
	t.Cleanup(broker.CloseAll)
	return broker
}

type testLogWriter struct{}

func (testLogWriter) Write(p []byte) (int, error) { return len(p), nil }

func testMeta(matchID, groupID, userID uuid.UUID, session string) matches.StreamMetadata {
	return matches.StreamMetadata{
		MatchID:   matchID,
		GroupID:   groupID,
		UserID:    userID,
		SessionID: []byte(session),
	}
}

func testSnapshot(matchID uuid.UUID, state string, revision int64) matches.Snapshot {
	return matches.Snapshot{
		MatchID:  matchID,
		State:    state,
		Revision: revision,
		Match: &matches.CompactMatch{
			Participants: []matches.CompactParticipant{},
			OpenSlots:    []string{matches.SideB},
			Events:       []matches.CompactEvent{},
		},
	}
}

func receiveUpdate(t *testing.T, ch <-chan matches.StreamUpdate) matches.StreamUpdate {
	t.Helper()
	select {
	case update, ok := <-ch:
		if !ok {
			t.Fatal("stream channel closed before update")
		}
		return update
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stream update")
		return matches.StreamUpdate{}
	}
}

func waitClosed(t *testing.T, ch <-chan matches.StreamUpdate) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for stream close")
		}
	}
}

func TestValkeyBrokerFansOutSnapshotsAcrossReplicas(t *testing.T) {
	replicaA := newTestBroker(t, 0, 0)
	replicaB := newTestBroker(t, 0, 0)
	ctx := context.Background()
	groupID := uuid.New()
	userID := uuid.New()
	matchID := uuid.New()

	updates, unsubscribe, err := replicaB.SubscribeMatch(ctx, testMeta(matchID, groupID, userID, "session-1"))
	if err != nil {
		t.Fatalf("SubscribeMatch() error = %v", err)
	}
	defer unsubscribe()

	replicaA.Publish(ctx, testSnapshot(matchID, matches.StateOpen, 2))
	update := receiveUpdate(t, updates)
	if update.State != matches.StateOpen || update.Revision != 2 {
		t.Fatalf("update metadata = %+v, want open revision 2", update)
	}
	var payload matches.Snapshot
	if err := json.Unmarshal(update.JSON, &payload); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if payload.MatchID != matchID || payload.Revision != 2 || payload.Match == nil || len(payload.Match.OpenSlots) != 1 {
		t.Fatalf("snapshot = %+v", payload)
	}

	// Updates for another match do not reach this match's subscribers.
	otherMatch := uuid.New()
	replicaA.Publish(ctx, testSnapshot(otherMatch, matches.StateOpen, 2))
	select {
	case update := <-updates:
		t.Fatalf("received unrelated update: %+v", update)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestValkeyBrokerTerminalSnapshotClosesStreams(t *testing.T) {
	publisher := newTestBroker(t, 0, 0)
	subscriber := newTestBroker(t, 0, 0)
	ctx := context.Background()
	matchID := uuid.New()

	updates, unsubscribe, err := subscriber.SubscribeMatch(ctx, testMeta(matchID, uuid.New(), uuid.New(), "session-terminal"))
	if err != nil {
		t.Fatalf("SubscribeMatch() error = %v", err)
	}
	defer unsubscribe()

	publisher.Publish(ctx, testSnapshot(matchID, matches.StateValid, 4))
	update := receiveUpdate(t, updates)
	if update.State != matches.StateValid || update.Revision != 4 {
		t.Fatalf("terminal update = %+v, want valid revision 4", update)
	}
	waitClosed(t, updates)
}

func TestValkeyBrokerRevocationControlMessages(t *testing.T) {
	tests := []struct {
		name        string
		meta        matches.StreamMetadata
		revoke      func(*ValkeyBroker)
		shouldClose bool
	}{
		{
			name:        "single session revoked",
			meta:        testMeta(uuid.New(), uuid.New(), uuid.New(), "session-abc"),
			revoke:      func(b *ValkeyBroker) { b.RevokeSession(context.Background(), []byte("session-abc")) },
			shouldClose: true,
		},
		{
			name:        "other session stays open",
			meta:        testMeta(uuid.New(), uuid.New(), uuid.New(), "session-other"),
			revoke:      func(b *ValkeyBroker) { b.RevokeSession(context.Background(), []byte("session-abc")) },
			shouldClose: false,
		},
		{
			name: "all user sessions revoked",
			meta: testMeta(uuid.New(), uuid.New(), uuid.MustParse("01900000-0000-7000-8000-0000000000a1"), "session-a"),
			revoke: func(b *ValkeyBroker) {
				b.RevokeUserSessions(context.Background(), uuid.MustParse("01900000-0000-7000-8000-0000000000a1"))
			},
			shouldClose: true,
		},
		{
			name: "membership removed",
			meta: testMeta(uuid.New(), uuid.MustParse("01900000-0000-7000-8000-0000000000b1"), uuid.MustParse("01900000-0000-7000-8000-0000000000a2"), "session-b"),
			revoke: func(b *ValkeyBroker) {
				b.RevokeMembership(context.Background(), uuid.MustParse("01900000-0000-7000-8000-0000000000b1"), uuid.MustParse("01900000-0000-7000-8000-0000000000a2"))
			},
			shouldClose: true,
		},
		{
			name: "membership removal for other user stays open",
			meta: testMeta(uuid.New(), uuid.MustParse("01900000-0000-7000-8000-0000000000b1"), uuid.MustParse("01900000-0000-7000-8000-0000000000a3"), "session-c"),
			revoke: func(b *ValkeyBroker) {
				b.RevokeMembership(context.Background(), uuid.MustParse("01900000-0000-7000-8000-0000000000b1"), uuid.MustParse("01900000-0000-7000-8000-0000000000a2"))
			},
			shouldClose: false,
		},
		{
			name: "group deleted",
			meta: testMeta(uuid.New(), uuid.MustParse("01900000-0000-7000-8000-0000000000b2"), uuid.New(), "session-d"),
			revoke: func(b *ValkeyBroker) {
				b.RevokeGroup(context.Background(), uuid.MustParse("01900000-0000-7000-8000-0000000000b2"))
			},
			shouldClose: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			publisher := newTestBroker(t, 0, 0)
			subscriber := newTestBroker(t, 0, 0)
			ch, unsubscribe, err := subscriber.SubscribeMatch(context.Background(), tt.meta)
			if err != nil {
				t.Fatalf("SubscribeMatch() error = %v", err)
			}
			defer unsubscribe()
			tt.revoke(publisher)
			if tt.shouldClose {
				waitClosed(t, ch)
				return
			}
			// A matching live update still arrives, proving the stream stayed open.
			publisher.Publish(context.Background(), testSnapshot(tt.meta.MatchID, matches.StateOpen, 2))
			receiveUpdate(t, ch)
		})
	}
}

func TestValkeyBrokerPerReplicaCaps(t *testing.T) {
	broker := newTestBroker(t, 1, 2)
	ctx := context.Background()
	matchID := uuid.New()
	groupID := uuid.New()
	_, unsub1, err := broker.SubscribeMatch(ctx, testMeta(matchID, groupID, uuid.New(), "s1"))
	if err != nil {
		t.Fatalf("first SubscribeMatch() error = %v", err)
	}
	defer unsub1()
	if _, _, err := broker.SubscribeMatch(ctx, testMeta(matchID, groupID, uuid.New(), "s2")); !errors.Is(err, service.ErrUnavailable) {
		t.Fatalf("second SubscribeMatch() error = %v, want ErrUnavailable", err)
	}
	// A different match still obeys the per-user cap.
	userID := uuid.New()
	for index, session := range []string{"u1", "u2"} {
		_, unsubscribe, err := broker.SubscribeMatch(ctx, testMeta(uuid.New(), groupID, userID, session))
		if err != nil {
			t.Fatalf("user stream %d error = %v", index, err)
		}
		defer unsubscribe()
	}
	if _, _, err := broker.SubscribeMatch(ctx, testMeta(uuid.New(), groupID, userID, "u3")); !errors.Is(err, service.ErrUnavailable) {
		t.Fatalf("third user stream error = %v, want ErrUnavailable", err)
	}
}

func TestValkeyBrokerCloseAllClosesLocalStreams(t *testing.T) {
	broker := newTestBroker(t, 0, 0)
	ch, _, err := broker.SubscribeMatch(context.Background(), testMeta(uuid.New(), uuid.New(), uuid.New(), "s"))
	if err != nil {
		t.Fatalf("SubscribeMatch() error = %v", err)
	}
	broker.CloseAll()
	waitClosed(t, ch)
	if _, _, err := broker.SubscribeMatch(context.Background(), testMeta(uuid.New(), uuid.New(), uuid.New(), "s2")); !errors.Is(err, service.ErrUnavailable) {
		t.Fatalf("SubscribeMatch after CloseAll error = %v, want ErrUnavailable", err)
	}
}

func TestValkeyBrokerCoalescesSlowSubscriber(t *testing.T) {
	subscriber := newTestBroker(t, 0, 0)
	ctx := context.Background()
	matchID := uuid.New()
	updates, unsubscribe, err := subscriber.SubscribeMatch(ctx, testMeta(matchID, uuid.New(), uuid.New(), "slow-session"))
	if err != nil {
		t.Fatalf("SubscribeMatch() error = %v", err)
	}
	defer unsubscribe()

	deliver := func(state string, revision int64) {
		t.Helper()
		payload, err := json.Marshal(testSnapshot(matchID, state, revision))
		if err != nil {
			t.Fatalf("marshal snapshot: %v", err)
		}
		subscriber.handleMessage(valkey.PubSubMessage{Channel: matchChannel(matchID), Message: string(payload)})
	}

	// Deliver synchronously without reading the subscriber channel so the
	// buffer fills and older updates are dropped in favor of the terminal one.
	for revision := int64(1); revision <= 12; revision++ {
		deliver(matches.StateOpen, revision)
	}
	deliver(matches.StateValid, 13)

	var received []matches.StreamUpdate
	for update := range updates {
		received = append(received, update)
	}
	if len(received) != streamBufferSize {
		t.Fatalf("received %d buffered updates, want %d", len(received), streamBufferSize)
	}
	last := received[len(received)-1]
	if last.State != matches.StateValid || last.Revision != 13 {
		t.Fatalf("latest buffered update = %+v, want valid revision 13", last)
	}
}
