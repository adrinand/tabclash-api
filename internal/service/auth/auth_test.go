package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

type fakeAccountsStore struct {
	createdID       []byte
	createdUserID   uuid.UUID
	createdAt       time.Time
	createdExpires  time.Time
	createCalls     int
	session         SessionUser
	sessionErr      error
	getSessionCalls int
	touchedID       []byte
	touchedLastSeen time.Time
	touchedExpires  time.Time
	touchedNow      time.Time
	touchCalls      int
	deletedID       []byte
	deletedAllFor   uuid.UUID
	user            User
	identities      []Identity
	accountErr      error
	updatedTimezone string
	updateCalls     int
	updateErr       error
	deleteAccount   struct {
		userID    uuid.UUID
		deletedAt time.Time
		auditID   uuid.UUID
		calls     int
	}
	deleteAccountErr error
}

func (f *fakeAccountsStore) CreateSession(_ context.Context, id []byte, userID uuid.UUID, createdAt, expiresAt time.Time) error {
	f.createCalls++
	f.createdID = append([]byte(nil), id...)
	f.createdUserID = userID
	f.createdAt = createdAt
	f.createdExpires = expiresAt
	return nil
}

func (f *fakeAccountsStore) GetSessionUser(_ context.Context, id []byte, _ time.Time) (SessionUser, error) {
	f.getSessionCalls++
	if f.sessionErr != nil {
		return SessionUser{}, f.sessionErr
	}
	if f.session.Session.ID == nil {
		f.session.Session.ID = append([]byte(nil), id...)
	}
	return f.session, nil
}

func (f *fakeAccountsStore) TouchSession(_ context.Context, id []byte, lastSeenAt, expiresAt, now time.Time) error {
	f.touchCalls++
	f.touchedID = append([]byte(nil), id...)
	f.touchedLastSeen = lastSeenAt
	f.touchedExpires = expiresAt
	f.touchedNow = now
	return nil
}

func (f *fakeAccountsStore) DeleteSession(_ context.Context, id []byte) error {
	f.deletedID = append([]byte(nil), id...)
	return nil
}

func (f *fakeAccountsStore) DeleteSessionsForUser(_ context.Context, userID uuid.UUID) error {
	f.deletedAllFor = userID
	return nil
}

func (f *fakeAccountsStore) GetAccount(_ context.Context, _ uuid.UUID) (User, []Identity, error) {
	if f.accountErr != nil {
		return User{}, nil, f.accountErr
	}
	user := f.user
	if f.updatedTimezone != "" {
		user.Timezone = f.updatedTimezone
	}
	return user, f.identities, nil
}

func (f *fakeAccountsStore) UpdateTimezone(_ context.Context, _ uuid.UUID, timezone string) error {
	f.updateCalls++
	if f.updateErr != nil {
		return f.updateErr
	}
	f.updatedTimezone = timezone
	return nil
}

func (f *fakeAccountsStore) DeleteAccount(_ context.Context, userID uuid.UUID, deletedAt time.Time, auditEventID uuid.UUID) error {
	f.deleteAccount.calls++
	if f.deleteAccountErr != nil {
		return f.deleteAccountErr
	}
	f.deleteAccount.userID = userID
	f.deleteAccount.deletedAt = deletedAt
	f.deleteAccount.auditID = auditEventID
	return nil
}

func newTestService(accounts AccountsStore) *Service {
	return newTestServiceWithRevoker(accounts, nil)
}

func newTestServiceWithRevoker(accounts AccountsStore, revoker StreamRevoker) *Service {
	svc := NewService(accounts, policy.NewPolicyService(), 720*time.Hour, time.Hour, revoker)
	svc.now = func() time.Time { return time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC) }
	return svc
}

func TestCreateSessionStoresTokenHash(t *testing.T) {
	accounts := &fakeAccountsStore{}
	svc := newTestService(accounts)
	svc.random = bytes.NewReader(bytes.Repeat([]byte{7}, SessionTokenBytes))
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	now := svc.now()

	rawToken, expiresAt, err := svc.CreateSession(context.Background(), userID)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(rawToken)
	if err != nil || len(decoded) != SessionTokenBytes {
		t.Fatalf("rawToken decode = %d bytes, err %v", len(decoded), err)
	}
	if rawToken == string(accounts.createdID) {
		t.Error("raw token was stored directly as the session id")
	}
	if !bytes.Equal(accounts.createdID, HashToken(rawToken)) {
		t.Error("stored session id is not the SHA-256 hash of the raw token")
	}
	if len(accounts.createdID) != 32 {
		t.Errorf("stored session id length = %d, want 32", len(accounts.createdID))
	}
	if accounts.createdUserID != userID {
		t.Errorf("created user = %v, want %v", accounts.createdUserID, userID)
	}
	if !accounts.createdAt.Equal(now) || !expiresAt.Equal(now.Add(720*time.Hour)) || !accounts.createdExpires.Equal(expiresAt) {
		t.Errorf("timestamps = created %v expires %v, want now %v and now+ttl", accounts.createdAt, expiresAt, now)
	}
}

func TestAuthenticateRejectsMalformedTokens(t *testing.T) {
	accounts := &fakeAccountsStore{sessionErr: errors.New("store should not be called")}
	svc := newTestService(accounts)

	tokens := []string{
		"",
		"not base64!",
		base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		base64.RawURLEncoding.EncodeToString(make([]byte, 33)),
	}
	for _, token := range tokens {
		if _, err := svc.Authenticate(context.Background(), token); !errors.Is(err, service.ErrUnauthenticated) {
			t.Errorf("Authenticate(%q) error = %v, want ErrUnauthenticated", token, err)
		}
	}
	if accounts.getSessionCalls != 0 {
		t.Errorf("store GetSessionUser calls = %d, want 0", accounts.getSessionCalls)
	}
}

func TestAuthenticateSlidesSessionAtMostOncePerRefreshInterval(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	rawToken := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, SessionTokenBytes))
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")

	tests := []struct {
		name          string
		lastSeenAt    time.Time
		wantRefreshed bool
	}{
		{name: "older than interval", lastSeenAt: now.Add(-2 * time.Hour), wantRefreshed: true},
		{name: "exactly interval", lastSeenAt: now.Add(-time.Hour), wantRefreshed: true},
		{name: "recent", lastSeenAt: now.Add(-30 * time.Minute), wantRefreshed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accounts := &fakeAccountsStore{session: SessionUser{
				Session: Session{ID: HashToken(rawToken), UserID: userID, ExpiresAt: now.Add(24 * time.Hour), LastSeenAt: tt.lastSeenAt},
				User:    User{ID: userID, Name: "Ana"},
			}}
			svc := newTestService(accounts)
			svc.now = func() time.Time { return now }

			state, err := svc.Authenticate(context.Background(), rawToken)
			if err != nil {
				t.Fatalf("Authenticate() error = %v", err)
			}
			if state.User.ID != userID || state.User.Name != "Ana" {
				t.Errorf("state.User = %+v", state.User)
			}
			if state.Refreshed != tt.wantRefreshed {
				t.Errorf("Refreshed = %v, want %v", state.Refreshed, tt.wantRefreshed)
			}
			if tt.wantRefreshed {
				if accounts.touchCalls != 1 {
					t.Fatalf("TouchSession calls = %d, want 1", accounts.touchCalls)
				}
				if !accounts.touchedLastSeen.Equal(now) || !accounts.touchedExpires.Equal(now.Add(720*time.Hour)) || !accounts.touchedNow.Equal(now) {
					t.Errorf("touched times = lastSeen %v expires %v now %v", accounts.touchedLastSeen, accounts.touchedExpires, accounts.touchedNow)
				}
				if !state.Session.LastSeenAt.Equal(now) || !state.Session.ExpiresAt.Equal(now.Add(720*time.Hour)) {
					t.Errorf("state session not updated: %+v", state.Session)
				}
			} else if accounts.touchCalls != 0 {
				t.Errorf("TouchSession calls = %d, want 0", accounts.touchCalls)
			}
		})
	}
}

func TestAuthenticateRejectsExpiredOrRevokedSession(t *testing.T) {
	svc := newTestService(&fakeAccountsStore{sessionErr: service.ErrUnauthenticated})
	rawToken := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{4}, SessionTokenBytes))
	if _, err := svc.Authenticate(context.Background(), rawToken); !errors.Is(err, service.ErrUnauthenticated) {
		t.Fatalf("Authenticate() error = %v, want ErrUnauthenticated", err)
	}
}

func TestLogoutAndLogoutAll(t *testing.T) {
	accounts := &fakeAccountsStore{}
	svc := newTestService(accounts)
	sessionID := []byte{1, 2, 3}
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")

	if err := svc.Logout(context.Background(), sessionID); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if !bytes.Equal(accounts.deletedID, sessionID) {
		t.Errorf("deleted session = %v, want %v", accounts.deletedID, sessionID)
	}
	if err := svc.LogoutAll(context.Background(), userID); err != nil {
		t.Fatalf("LogoutAll() error = %v", err)
	}
	if accounts.deletedAllFor != userID {
		t.Errorf("deleted-all user = %v, want %v", accounts.deletedAllFor, userID)
	}
}

func TestMeAndUpdateTimezone(t *testing.T) {
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	email := "ana@example.com"
	accounts := &fakeAccountsStore{
		user:       User{ID: userID, Name: "Ana", Email: &email, Timezone: "UTC"},
		identities: []Identity{{Provider: "google"}},
	}
	svc := newTestService(accounts)

	me, err := svc.Me(context.Background(), userID)
	if err != nil {
		t.Fatalf("Me() error = %v", err)
	}
	if me.ID != userID || me.Name != "Ana" || len(me.Identities) != 1 || me.Timezone != "UTC" {
		t.Errorf("Me() = %+v", me)
	}

	updated, err := svc.UpdateTimezone(context.Background(), userID, "Europe/Madrid")
	if err != nil {
		t.Fatalf("UpdateTimezone() error = %v", err)
	}
	if accounts.updateCalls != 1 || accounts.updatedTimezone != "Europe/Madrid" || updated.Timezone != "Europe/Madrid" {
		t.Errorf("timezone update = calls %d updated %q me %+v", accounts.updateCalls, accounts.updatedTimezone, updated)
	}

	fallback, err := svc.UpdateTimezone(context.Background(), userID, "  ")
	if err != nil {
		t.Fatalf("UpdateTimezone(empty) error = %v", err)
	}
	if fallback.Timezone != "UTC" {
		t.Errorf("empty timezone fallback = %q, want UTC", fallback.Timezone)
	}

	for _, invalid := range []string{"Not/A_Zone", "Local"} {
		if _, err := svc.UpdateTimezone(context.Background(), userID, invalid); !errors.Is(err, service.ErrValidation) {
			t.Errorf("UpdateTimezone(%q) error = %v, want ErrValidation", invalid, err)
		}
	}

	accounts.updateErr = errors.New("db unavailable")
	if _, err := svc.UpdateTimezone(context.Background(), userID, "UTC"); err == nil {
		t.Error("UpdateTimezone() error = nil, want error")
	}
}

func TestDeleteAccountRequiresFreshSession(t *testing.T) {
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name             string
		userID           uuid.UUID
		sessionCreatedAt time.Time
		wantErr          error
		wantStoreCalls   int
	}{
		{
			name:             "fresh session",
			userID:           userID,
			sessionCreatedAt: now.Add(-time.Minute),
			wantStoreCalls:   1,
		},
		{
			name:             "exactly at reauth window",
			userID:           userID,
			sessionCreatedAt: now.Add(-AccountReauthWindow),
			wantStoreCalls:   1,
		},
		{
			name:             "stale session",
			userID:           userID,
			sessionCreatedAt: now.Add(-AccountReauthWindow - time.Second),
			wantErr:          service.ErrForbidden,
			wantStoreCalls:   0,
		},
		{
			name:             "missing session creation time",
			userID:           userID,
			sessionCreatedAt: time.Time{},
			wantErr:          service.ErrForbidden,
			wantStoreCalls:   0,
		},
		{
			name:             "policy denies missing actor",
			userID:           uuid.Nil,
			sessionCreatedAt: now.Add(-time.Minute),
			wantErr:          service.ErrUnauthenticated,
			wantStoreCalls:   0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			accounts := &fakeAccountsStore{}
			svc := newTestService(accounts)

			err := svc.DeleteAccount(context.Background(), tt.userID, tt.sessionCreatedAt)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("DeleteAccount() error = %v, want %v", err, tt.wantErr)
			}
			if accounts.deleteAccount.calls != tt.wantStoreCalls {
				t.Fatalf("DeleteAccount store calls = %d, want %d", accounts.deleteAccount.calls, tt.wantStoreCalls)
			}
			if tt.wantStoreCalls == 0 {
				return
			}
			if accounts.deleteAccount.userID != userID {
				t.Errorf("store user ID = %v, want %v", accounts.deleteAccount.userID, userID)
			}
			if !accounts.deleteAccount.deletedAt.Equal(now) {
				t.Errorf("store deleted_at = %v, want %v", accounts.deleteAccount.deletedAt, now)
			}
			if accounts.deleteAccount.auditID == uuid.Nil {
				t.Error("store audit event ID is nil")
			}
		})
	}
}

func TestDeleteAccountPropagatesStoreError(t *testing.T) {
	accounts := &fakeAccountsStore{deleteAccountErr: errors.New("db unavailable")}
	svc := newTestService(accounts)
	now := svc.now()

	err := svc.DeleteAccount(context.Background(), uuid.New(), now)
	if !errors.Is(err, accounts.deleteAccountErr) {
		t.Fatalf("DeleteAccount() error = %v, want %v", err, accounts.deleteAccountErr)
	}
	if accounts.deleteAccount.calls != 1 {
		t.Errorf("DeleteAccount store calls = %d, want 1", accounts.deleteAccount.calls)
	}
}

type fakeStreamRevoker struct {
	sessions []string
	users    []uuid.UUID
}

func (f *fakeStreamRevoker) RevokeSession(_ context.Context, sessionID []byte) {
	f.sessions = append(f.sessions, string(sessionID))
}

func (f *fakeStreamRevoker) RevokeUserSessions(_ context.Context, userID uuid.UUID) {
	f.users = append(f.users, userID)
}

func TestSessionLifecyclePublishesRevocationAndChecksActiveSession(t *testing.T) {
	accounts := &fakeAccountsStore{}
	revoker := &fakeStreamRevoker{}
	svc := newTestServiceWithRevoker(accounts, revoker)
	ctx := context.Background()
	sessionID := []byte{7, 8, 9}
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")

	if active, err := svc.SessionActive(ctx, sessionID); err != nil || !active {
		t.Fatalf("SessionActive(live) = %v, %v; want true, nil", active, err)
	}
	accounts.sessionErr = service.ErrUnauthenticated
	if active, err := svc.SessionActive(ctx, sessionID); err != nil || active {
		t.Fatalf("SessionActive(revoked) = %v, %v; want false, nil", active, err)
	}
	if active, err := svc.SessionActive(ctx, nil); err != nil || active {
		t.Fatalf("SessionActive(empty) = %v, %v; want false, nil", active, err)
	}

	if err := svc.Logout(ctx, sessionID); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if err := svc.LogoutAll(ctx, userID); err != nil {
		t.Fatalf("LogoutAll() error = %v", err)
	}
	if err := svc.DeleteAccount(ctx, userID, svc.now()); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}
	if len(revoker.sessions) != 1 || revoker.sessions[0] != string(sessionID) {
		t.Errorf("revoked sessions = %q, want [%q]", revoker.sessions, string(sessionID))
	}
	if len(revoker.users) != 2 || revoker.users[0] != userID || revoker.users[1] != userID {
		t.Errorf("revoked users = %v, want user twice", revoker.users)
	}
}
