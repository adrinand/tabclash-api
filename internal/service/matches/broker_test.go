package matches

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
)

const testStreamBufferSize = 8

// testBroker is the test-only UpdateBroker used by service unit tests. It
// records published snapshots and fans them out to local subscribers. The
// production Valkey broker is tested in internal/realtime.
type testBroker struct {
	mu        sync.Mutex
	closed    bool
	snapshots []Snapshot
	byMatch   map[uuid.UUID]map[*testSubscriber]struct{}
}

type testSubscriber struct {
	matchID uuid.UUID
	ch      chan StreamUpdate
}

func newTestBroker() *testBroker {
	return &testBroker{byMatch: make(map[uuid.UUID]map[*testSubscriber]struct{})}
}

func (b *testBroker) SubscribeMatch(_ context.Context, meta StreamMetadata) (<-chan StreamUpdate, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil, service.ErrUnavailable
	}
	sub := &testSubscriber{matchID: meta.MatchID, ch: make(chan StreamUpdate, testStreamBufferSize)}
	if b.byMatch[meta.MatchID] == nil {
		b.byMatch[meta.MatchID] = make(map[*testSubscriber]struct{})
	}
	b.byMatch[meta.MatchID][sub] = struct{}{}
	return sub.ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.removeLocked(sub)
	}, nil
}

func (b *testBroker) removeLocked(sub *testSubscriber) {
	if _, ok := b.byMatch[sub.matchID][sub]; !ok {
		return
	}
	delete(b.byMatch[sub.matchID], sub)
	if len(b.byMatch[sub.matchID]) == 0 {
		delete(b.byMatch, sub.matchID)
	}
	close(sub.ch)
}

func (b *testBroker) Publish(_ context.Context, snapshot Snapshot) {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return
	}
	update := StreamUpdate{State: snapshot.State, Revision: snapshot.Revision, JSON: data}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.snapshots = append(b.snapshots, snapshot)
	subs := b.byMatch[snapshot.MatchID]
	for sub := range subs {
		select {
		case sub.ch <- update:
		default:
			select {
			case <-sub.ch:
			default:
			}
			select {
			case sub.ch <- update:
			default:
			}
		}
	}
	if isTerminalState(snapshot.State) {
		for sub := range subs {
			b.removeLocked(sub)
		}
	}
}

func (b *testBroker) CloseAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for _, subs := range b.byMatch {
		for sub := range subs {
			b.removeLocked(sub)
		}
	}
	b.byMatch = make(map[uuid.UUID]map[*testSubscriber]struct{})
}

func (b *testBroker) take() []Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := append([]Snapshot(nil), b.snapshots...)
	b.snapshots = nil
	return out
}
