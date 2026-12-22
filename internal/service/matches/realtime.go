package matches

import (
	"sync"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
)

const (
	streamBufferSize   = 8
	maxMatchStreamSubs = 64
	maxUserStreamSubs  = 8
)

// UpdateBroker fans out live match updates to authenticated and public
// subscribers. The in-process implementation serves the single-replica
// deployment; a shared bus can replace it behind this interface.
type UpdateBroker interface {
	SubscribeMatch(matchID, userID uuid.UUID) (<-chan Update, func(), error)
	SubscribeToken(matchID uuid.UUID, token string) (<-chan Update, func(), error)
	Publish(matchID uuid.UUID, state, status string)
	CloseMatch(matchID uuid.UUID)
	InvalidateToken(token string)
	CloseAll()
}

// matchUpdateBroker fans out lightweight match updates to authenticated match
// subscribers and public share-token subscribers.
type matchUpdateBroker struct {
	mu      sync.Mutex
	closed  bool
	byMatch map[uuid.UUID]map[*matchUpdateSubscriber]struct{}
	byToken map[string]map[*matchUpdateSubscriber]struct{}
	byUser  map[uuid.UUID]int
}

type matchUpdateSubscriber struct {
	matchID uuid.UUID
	userID  uuid.UUID
	token   string
	ch      chan Update
}

func newMatchUpdateBroker() *matchUpdateBroker {
	return &matchUpdateBroker{
		byMatch: make(map[uuid.UUID]map[*matchUpdateSubscriber]struct{}),
		byToken: make(map[string]map[*matchUpdateSubscriber]struct{}),
		byUser:  make(map[uuid.UUID]int),
	}
}

// NewMemoryUpdateBroker constructs the in-process update broker.
func NewMemoryUpdateBroker() UpdateBroker { return newMatchUpdateBroker() }

var _ UpdateBroker = (*matchUpdateBroker)(nil)

func (b *matchUpdateBroker) SubscribeMatch(matchID, userID uuid.UUID) (<-chan Update, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil, service.ErrUnavailable
	}
	if len(b.byMatch[matchID]) >= maxMatchStreamSubs || b.byUser[userID] >= maxUserStreamSubs {
		return nil, nil, service.ErrUnavailable
	}
	sub := &matchUpdateSubscriber{matchID: matchID, userID: userID, ch: make(chan Update, streamBufferSize)}
	if b.byMatch[matchID] == nil {
		b.byMatch[matchID] = make(map[*matchUpdateSubscriber]struct{})
	}
	b.byMatch[matchID][sub] = struct{}{}
	if userID != uuid.Nil {
		b.byUser[userID]++
	}
	return sub.ch, func() { b.unsubscribe(sub) }, nil
}

func (b *matchUpdateBroker) SubscribeToken(matchID uuid.UUID, token string) (<-chan Update, func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, nil, service.ErrUnavailable
	}
	if len(b.byMatch[matchID]) >= maxMatchStreamSubs {
		return nil, nil, service.ErrUnavailable
	}
	sub := &matchUpdateSubscriber{matchID: matchID, token: token, ch: make(chan Update, streamBufferSize)}
	if b.byMatch[matchID] == nil {
		b.byMatch[matchID] = make(map[*matchUpdateSubscriber]struct{})
	}
	b.byMatch[matchID][sub] = struct{}{}
	if b.byToken[token] == nil {
		b.byToken[token] = make(map[*matchUpdateSubscriber]struct{})
	}
	b.byToken[token][sub] = struct{}{}
	return sub.ch, func() { b.unsubscribe(sub) }, nil
}

func (b *matchUpdateBroker) unsubscribe(sub *matchUpdateSubscriber) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(sub)
}

func (b *matchUpdateBroker) removeLocked(sub *matchUpdateSubscriber) {
	subs, ok := b.byMatch[sub.matchID]
	if !ok {
		return
	}
	if _, exists := subs[sub]; !exists {
		return
	}
	delete(subs, sub)
	if len(subs) == 0 {
		delete(b.byMatch, sub.matchID)
	}
	if sub.token != "" {
		if tokenSubs, ok := b.byToken[sub.token]; ok {
			delete(tokenSubs, sub)
			if len(tokenSubs) == 0 {
				delete(b.byToken, sub.token)
			}
		}
	}
	if sub.userID != uuid.Nil {
		b.byUser[sub.userID]--
		if b.byUser[sub.userID] <= 0 {
			delete(b.byUser, sub.userID)
		}
	}
	close(sub.ch)
}

// publish sends an update without blocking on slow subscribers. A full
// subscriber buffer drops its oldest pending signal so the latest one fits.
func (b *matchUpdateBroker) Publish(matchID uuid.UUID, state, status string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	update := Update{MatchID: matchID, State: state, Status: status}
	for sub := range b.byMatch[matchID] {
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
}

// closeMatch closes every subscriber stream bound to a match, including public
// share-token subscribers. Used after a terminal update or non-open state.
func (b *matchUpdateBroker) CloseMatch(matchID uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range b.byMatch[matchID] {
		b.removeLocked(sub)
	}
}

// invalidateToken closes every subscriber bound to a rotated-out share token.
func (b *matchUpdateBroker) InvalidateToken(token string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range b.byToken[token] {
		b.removeLocked(sub)
	}
}

// closeAll closes every subscriber stream and rejects new subscriptions.
func (b *matchUpdateBroker) CloseAll() {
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
	b.byMatch = make(map[uuid.UUID]map[*matchUpdateSubscriber]struct{})
	b.byToken = make(map[string]map[*matchUpdateSubscriber]struct{})
	b.byUser = make(map[uuid.UUID]int)
}
