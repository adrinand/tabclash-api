package realtime

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/valkey-io/valkey-go"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/matches"
)

const (
	revocationChannel        = "tabclash:stream-revocations"
	matchChannelPrefix       = "tabclash:match:"
	publishTimeout           = 2 * time.Second
	streamBufferSize         = 8
	reconnectInitialWait     = 500 * time.Millisecond
	reconnectMaxWait         = 5 * time.Second
	defaultMaxPerMatch       = 64
	defaultMaxPerUser        = 8
	revocationKindSession    = "session_revoked"
	revocationKindUser       = "user_sessions_revoked"
	revocationKindMembership = "membership_removed"
	revocationKindGroup      = "group_deleted"
)

// Config configures the Valkey-backed broker.
type Config struct {
	URL                string
	MaxStreamsPerMatch int
	MaxStreamsPerUser  int
	Logger             *slog.Logger
}

// ValkeyBroker fans compact match snapshots through Valkey Pub/Sub and
// forwards targeted stream revocation messages to local subscribers.
type ValkeyBroker struct {
	opt         valkey.ClientOption
	logger      *slog.Logger
	maxPerMatch int
	maxPerUser  int
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	closed      bool
	healthy     bool
	readyCh     chan struct{}
	conn        *brokerConn
	nextConnID  uint64
	byMatch     map[uuid.UUID]map[*subscriber]struct{}
	all         map[*subscriber]struct{}
	userCount   map[uuid.UUID]int
}

type brokerConn struct {
	connID            uint64
	client            valkey.Client
	dedicated         valkey.DedicatedClient
	release           func()
	errCh             <-chan error
	subscribedMatches map[uuid.UUID]struct{}
}

type subscriber struct {
	matchID   uuid.UUID
	groupID   uuid.UUID
	userID    uuid.UUID
	sessionID string
	ch        chan matches.StreamUpdate
}

type revocationMessage struct {
	Kind      string `json:"kind"`
	SessionID string `json:"session_id,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	GroupID   string `json:"group_id,omitempty"`
}

// NewValkeyBroker validates the URL and starts the background subscriber loop.
// The API may start while Valkey is temporarily unreachable; stream
// subscriptions return ErrUnavailable until the subscriber is healthy.
func NewValkeyBroker(ctx context.Context, cfg Config) (*ValkeyBroker, error) {
	opt, err := valkey.ParseURL(strings.TrimSpace(cfg.URL))
	if err != nil {
		return nil, errors.New("invalid VALKEY_URL")
	}
	opt.ForceSingleClient = true
	opt.DisableRetry = true
	if cfg.MaxStreamsPerMatch <= 0 {
		cfg.MaxStreamsPerMatch = defaultMaxPerMatch
	}
	if cfg.MaxStreamsPerUser <= 0 {
		cfg.MaxStreamsPerUser = defaultMaxPerUser
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	b := &ValkeyBroker{
		opt:         opt,
		logger:      logger,
		maxPerMatch: cfg.MaxStreamsPerMatch,
		maxPerUser:  cfg.MaxStreamsPerUser,
		ctx:         runCtx,
		cancel:      cancel,
		readyCh:     make(chan struct{}),
		byMatch:     make(map[uuid.UUID]map[*subscriber]struct{}),
		all:         make(map[*subscriber]struct{}),
		userCount:   make(map[uuid.UUID]int),
	}
	go b.run()
	return b, nil
}

func matchChannel(matchID uuid.UUID) string {
	return matchChannelPrefix + matchID.String()
}

func subscribeChannel(ctx context.Context, client valkey.DedicatedClient, channel string) error {
	return client.Do(ctx, client.B().Subscribe().Channel(channel).Build()).Error()
}

// WaitReady waits until the subscriber connection and revocation subscription
// are active, or ctx ends.
func (b *ValkeyBroker) WaitReady(ctx context.Context) error {
	for {
		b.mu.Lock()
		if b.healthy {
			b.mu.Unlock()
			return nil
		}
		if b.closed {
			b.mu.Unlock()
			return service.ErrUnavailable
		}
		ch := b.readyCh
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

func (b *ValkeyBroker) run() {
	wait := reconnectInitialWait
	for {
		if b.ctx.Err() != nil {
			return
		}
		conn, err := b.connect()
		if err != nil {
			b.logger.WarnContext(b.ctx, "valkey subscription connect failed", "error", err)
			if !sleepWithContext(b.ctx, wait) {
				return
			}
			wait = min(wait*2, reconnectMaxWait)
			continue
		}
		wait = reconnectInitialWait
		if !b.install(conn) {
			b.cleanupConn(conn)
			return
		}
		select {
		case <-b.ctx.Done():
		case <-conn.errCh:
		}
		b.dropConnection(conn.connID, "subscription connection lost")
		if b.ctx.Err() != nil {
			return
		}
		if !sleepWithContext(b.ctx, wait) {
			return
		}
		wait = min(wait*2, reconnectMaxWait)
	}
}

func (b *ValkeyBroker) connect() (*brokerConn, error) {
	client, err := valkey.NewClient(b.opt)
	if err != nil {
		if client != nil {
			client.Close()
		}
		return nil, err
	}
	cc, release := client.Dedicate()
	errCh := cc.SetPubSubHooks(valkey.PubSubHooks{OnMessage: b.handleMessage})
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	if err := subscribeChannel(ctx, cc, revocationChannel); err != nil {
		release()
		client.Close()
		return nil, err
	}
	return &brokerConn{
		client:            client,
		dedicated:         cc,
		release:           release,
		errCh:             errCh,
		subscribedMatches: make(map[uuid.UUID]struct{}),
	}, nil
}

func (b *ValkeyBroker) install(conn *brokerConn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.ctx.Err() != nil {
		return false
	}
	b.nextConnID++
	conn.connID = b.nextConnID
	b.conn = conn
	b.healthy = true
	close(b.readyCh)
	return true
}

func (b *ValkeyBroker) cleanupConn(conn *brokerConn) {
	if conn.release != nil {
		conn.release()
		conn.release = nil
	}
	if conn.client != nil {
		conn.client.Close()
	}
}

func (b *ValkeyBroker) dropConnection(connID uint64, reason string) {
	b.mu.Lock()
	if b.conn == nil || b.conn.connID != connID {
		b.mu.Unlock()
		return
	}
	conn := b.conn
	b.conn = nil
	b.healthy = false
	b.readyCh = make(chan struct{})
	closedStreams := b.removeAllLocked()
	b.mu.Unlock()
	if !b.closed {
		b.logger.WarnContext(b.ctx, "closing match streams after broker disconnect",
			"reason", reason, "streams", closedStreams)
	}
	b.cleanupConn(conn)
}

// SubscribeMatch registers a local stream and subscribes this replica to the
// match channel while the first local subscriber is present.
func (b *ValkeyBroker) SubscribeMatch(ctx context.Context, meta matches.StreamMetadata) (<-chan matches.StreamUpdate, func(), error) {
	if meta.MatchID == uuid.Nil || meta.GroupID == uuid.Nil || meta.UserID == uuid.Nil || len(meta.SessionID) == 0 {
		return nil, nil, service.ErrUnauthenticated
	}
	b.mu.Lock()
	if b.closed || !b.healthy || b.conn == nil {
		b.mu.Unlock()
		return nil, nil, service.ErrUnavailable
	}
	if len(b.byMatch[meta.MatchID]) >= b.maxPerMatch || b.userCount[meta.UserID] >= b.maxPerUser {
		b.mu.Unlock()
		return nil, nil, service.ErrUnavailable
	}
	conn := b.conn
	if len(b.byMatch[meta.MatchID]) == 0 {
		if _, already := conn.subscribedMatches[meta.MatchID]; !already {
			cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := subscribeChannel(cmdCtx, conn.dedicated, matchChannel(meta.MatchID))
			cancel()
			if err != nil {
				connID := conn.connID
				b.mu.Unlock()
				if ctx.Err() != nil {
					return nil, nil, service.ErrUnavailable
				}
				b.logger.WarnContext(ctx, "valkey match subscribe failed", "match_id", meta.MatchID, "error", err)
				b.dropConnection(connID, "match subscribe failed")
				return nil, nil, service.ErrUnavailable
			}
			conn.subscribedMatches[meta.MatchID] = struct{}{}
		}
	}
	sub := &subscriber{
		matchID:   meta.MatchID,
		groupID:   meta.GroupID,
		userID:    meta.UserID,
		sessionID: hex.EncodeToString(meta.SessionID),
		ch:        make(chan matches.StreamUpdate, streamBufferSize),
	}
	if b.byMatch[sub.matchID] == nil {
		b.byMatch[sub.matchID] = make(map[*subscriber]struct{})
	}
	b.byMatch[sub.matchID][sub] = struct{}{}
	b.all[sub] = struct{}{}
	b.userCount[sub.userID]++
	b.mu.Unlock()
	return sub.ch, func() { b.unsubscribe(sub) }, nil
}

func (b *ValkeyBroker) unsubscribe(sub *subscriber) {
	b.mu.Lock()
	matchID, removed := b.removeLocked(sub)
	unsub := removed && len(b.byMatch[matchID]) == 0
	b.mu.Unlock()
	if unsub {
		b.unsubscribeMatchIfIdle(matchID)
	}
}

func (b *ValkeyBroker) removeLocked(sub *subscriber) (uuid.UUID, bool) {
	if _, ok := b.all[sub]; !ok {
		return uuid.Nil, false
	}
	delete(b.all, sub)
	if subs := b.byMatch[sub.matchID]; subs != nil {
		delete(subs, sub)
		if len(subs) == 0 {
			delete(b.byMatch, sub.matchID)
		}
	}
	b.userCount[sub.userID]--
	if b.userCount[sub.userID] <= 0 {
		delete(b.userCount, sub.userID)
	}
	close(sub.ch)
	return sub.matchID, true
}

func (b *ValkeyBroker) removeAllLocked() int {
	count := len(b.all)
	for sub := range b.all {
		b.removeLocked(sub)
	}
	b.byMatch = make(map[uuid.UUID]map[*subscriber]struct{})
	b.all = make(map[*subscriber]struct{})
	b.userCount = make(map[uuid.UUID]int)
	return count
}

func (b *ValkeyBroker) unsubscribeMatchIfIdle(matchID uuid.UUID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || !b.healthy || b.conn == nil || len(b.byMatch[matchID]) > 0 {
		return
	}
	conn := b.conn
	if _, ok := conn.subscribedMatches[matchID]; !ok {
		return
	}
	delete(conn.subscribedMatches, matchID)
	ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
	defer cancel()
	if err := conn.dedicated.Do(ctx, conn.dedicated.B().Unsubscribe().Channel(matchChannel(matchID)).Build()).Error(); err != nil && !errors.Is(err, context.Canceled) {
		b.logger.WarnContext(b.ctx, "valkey match unsubscribe failed", "match_id", matchID, "error", err)
	}
}

// Publish sends one pre-serialized compact snapshot to the match channel.
// Publication is best-effort after commit and never blocks on a missing broker.
func (b *ValkeyBroker) Publish(ctx context.Context, snapshot matches.Snapshot) {
	b.publish(ctx, matchChannel(snapshot.MatchID), snapshot)
}

// RevokeSession closes local streams bound to one session after logout.
func (b *ValkeyBroker) RevokeSession(ctx context.Context, sessionID []byte) {
	b.publish(ctx, revocationChannel, revocationMessage{
		Kind:      revocationKindSession,
		SessionID: hex.EncodeToString(sessionID),
	})
}

// RevokeUserSessions closes local streams for every session of a user.
func (b *ValkeyBroker) RevokeUserSessions(ctx context.Context, userID uuid.UUID) {
	b.publish(ctx, revocationChannel, revocationMessage{
		Kind:   revocationKindUser,
		UserID: userID.String(),
	})
}

// RevokeMembership closes local streams for a user in a group after removal or
// leaving.
func (b *ValkeyBroker) RevokeMembership(ctx context.Context, groupID, userID uuid.UUID) {
	b.publish(ctx, revocationChannel, revocationMessage{
		Kind:    revocationKindMembership,
		GroupID: groupID.String(),
		UserID:  userID.String(),
	})
}

// RevokeGroup closes local streams for every match in a deleted group.
func (b *ValkeyBroker) RevokeGroup(ctx context.Context, groupID uuid.UUID) {
	b.publish(ctx, revocationChannel, revocationMessage{
		Kind:    revocationKindGroup,
		GroupID: groupID.String(),
	})
}

func (b *ValkeyBroker) publish(ctx context.Context, channel string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	b.mu.Lock()
	healthy := b.healthy && b.conn != nil && !b.closed
	var client valkey.Client
	if healthy {
		client = b.conn.client
	}
	b.mu.Unlock()
	if !healthy || client == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishTimeout)
	defer cancel()
	if err := client.Do(ctx, client.B().Publish().Channel(channel).Message(string(data)).Build()).Error(); err != nil {
		b.logger.WarnContext(ctx, "valkey publish failed", "channel", channel, "error", err)
	}
}

func (b *ValkeyBroker) handleMessage(msg valkey.PubSubMessage) {
	if msg.Channel == revocationChannel {
		b.handleStreamRevocation(msg.Message)
		return
	}
	if !strings.HasPrefix(msg.Channel, matchChannelPrefix) {
		return
	}
	var head struct {
		MatchID  uuid.UUID `json:"match_id"`
		State    string    `json:"state"`
		Revision int64     `json:"revision"`
	}
	if err := json.Unmarshal([]byte(msg.Message), &head); err != nil {
		b.logger.WarnContext(b.ctx, "invalid match snapshot payload", "channel", msg.Channel, "error", err)
		return
	}
	if head.MatchID == uuid.Nil || head.Revision <= 0 {
		return
	}
	if msg.Channel != matchChannel(head.MatchID) {
		return
	}
	update := matches.StreamUpdate{State: head.State, Revision: head.Revision, JSON: []byte(msg.Message)}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	subs := b.byMatch[head.MatchID]
	terminal := head.State == matches.StateValid ||
		head.State == matches.StateVoided ||
		head.State == matches.StateExpired
	var removed []*subscriber
	for sub := range subs {
		enqueueSnapshot(sub.ch, update)
		if terminal {
			removed = append(removed, sub)
		}
	}
	for _, sub := range removed {
		b.removeLocked(sub)
	}
	shouldUnsub := terminal && len(subs) == 0
	b.mu.Unlock()
	if shouldUnsub {
		go b.unsubscribeMatchIfIdle(head.MatchID)
	}
}

func (b *ValkeyBroker) handleStreamRevocation(raw string) {
	var msg revocationMessage
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		b.logger.WarnContext(b.ctx, "invalid stream revocation payload", "error", err)
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	var removedMatches []uuid.UUID
	for sub := range b.all {
		if revocationMatchesSubscriber(msg, sub) {
			if matchID, ok := b.removeLocked(sub); ok {
				removedMatches = append(removedMatches, matchID)
			}
		}
	}
	b.mu.Unlock()
	seen := make(map[uuid.UUID]struct{}, len(removedMatches))
	for _, matchID := range removedMatches {
		if _, ok := seen[matchID]; ok {
			continue
		}
		seen[matchID] = struct{}{}
		go b.unsubscribeMatchIfIdle(matchID)
	}
}

func revocationMatchesSubscriber(msg revocationMessage, sub *subscriber) bool {
	switch msg.Kind {
	case revocationKindSession:
		return msg.SessionID != "" && msg.SessionID == sub.sessionID
	case revocationKindUser:
		return msg.UserID == sub.userID.String()
	case revocationKindMembership:
		return msg.GroupID == sub.groupID.String() && msg.UserID == sub.userID.String()
	case revocationKindGroup:
		return msg.GroupID == sub.groupID.String()
	default:
		return false
	}
}

func enqueueSnapshot(ch chan matches.StreamUpdate, update matches.StreamUpdate) {
	select {
	case ch <- update:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- update:
		default:
		}
	}
}

// CloseAll closes local streams, stops the subscriber loop, and releases the
// Valkey clients.
func (b *ValkeyBroker) CloseAll() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.healthy = false
	b.removeAllLocked()
	b.mu.Unlock()
	b.cancel()
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
