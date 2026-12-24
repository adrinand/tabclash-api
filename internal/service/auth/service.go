// Package auth implements session, account, and OIDC business logic.
package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

// AccountReauthWindow is how recently the current session must have been
// created before sensitive account changes such as deletion are allowed.
const AccountReauthWindow = 5 * time.Minute

// AccountsStore is the persistence contract consumed by auth services.
type AccountsStore interface {
	CreateSession(ctx context.Context, id []byte, userID uuid.UUID, createdAt, expiresAt time.Time) error
	GetSessionUser(ctx context.Context, id []byte, now time.Time) (SessionUser, error)
	TouchSession(ctx context.Context, id []byte, lastSeenAt, expiresAt, now time.Time) error
	DeleteSession(ctx context.Context, id []byte) error
	DeleteSessionsForUser(ctx context.Context, userID uuid.UUID) error
	GetAccount(ctx context.Context, userID uuid.UUID) (User, []Identity, error)
	UpdateTimezone(ctx context.Context, userID uuid.UUID, timezone string) error
	DeleteAccount(ctx context.Context, userID uuid.UUID, deletedAt time.Time, auditEventID uuid.UUID) error
}

// PolicyService is the authorization behavior consumed by auth services.
type PolicyService interface {
	CanDeleteOwnAccount(actorID, targetID uuid.UUID) policy.Decision
}

// StreamRevoker publishes targeted revocation control messages for live match
// streams hosted on any API replica.
type StreamRevoker interface {
	RevokeSession(ctx context.Context, sessionID []byte)
	RevokeUserSessions(ctx context.Context, userID uuid.UUID)
}

// SessionService is the session behavior consumed by OIDC sign-in.
type SessionService interface {
	CreateSession(ctx context.Context, userID uuid.UUID) (string, time.Time, error)
	PrepareSession(now time.Time) (rawToken string, id []byte, expiresAt time.Time, err error)
}

// Service manages sessions and account operations.
type Service struct {
	accounts        AccountsStore
	policy          PolicyService
	revoker         StreamRevoker
	sessionTTL      time.Duration
	refreshInterval time.Duration
	now             func() time.Time
	random          io.Reader
}

// NewService constructs a Service with its dependencies, session lifetime,
// sliding-refresh interval, and live-stream revocation publisher.
func NewService(accounts AccountsStore, policyService PolicyService, sessionTTL, refreshInterval time.Duration, revoker StreamRevoker) *Service {
	return &Service{
		accounts:        accounts,
		policy:          policyService,
		revoker:         revoker,
		sessionTTL:      sessionTTL,
		refreshInterval: refreshInterval,
		now:             time.Now,
		random:          rand.Reader,
	}
}

// CreateSession issues a new opaque session token for userID and returns the
// raw token and its expiry. Only the token hash is stored server-side.
func (s *Service) CreateSession(ctx context.Context, userID uuid.UUID) (string, time.Time, error) {
	now := s.now().UTC()
	rawToken, id, expiresAt, err := s.PrepareSession(now)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := s.accounts.CreateSession(ctx, id, userID, now, expiresAt); err != nil {
		return "", time.Time{}, err
	}
	return rawToken, expiresAt, nil
}

// PrepareSession generates a raw session token, its hash, and expiry without
// persisting the session.
func (s *Service) PrepareSession(now time.Time) (rawToken string, id []byte, expiresAt time.Time, err error) {
	rawToken, err = generateRawToken(s.random)
	if err != nil {
		return "", nil, time.Time{}, err
	}
	return rawToken, HashToken(rawToken), now.Add(s.sessionTTL), nil
}

// Authenticate resolves a raw session token to a user, rejects expired or
// revoked sessions, and slides expiry at most once per refresh interval.
func (s *Service) Authenticate(ctx context.Context, rawToken string) (AuthState, error) {
	sessionID, err := parseSessionToken(rawToken)
	if err != nil {
		return AuthState{}, service.ErrUnauthenticated
	}
	now := s.now().UTC()
	resolved, err := s.accounts.GetSessionUser(ctx, sessionID, now)
	if err != nil {
		return AuthState{}, err
	}

	state := AuthState{
		Session: resolved.Session,
		User:    resolved.User,
	}
	if !now.Before(resolved.Session.LastSeenAt.Add(s.refreshInterval)) {
		newExpiresAt := now.Add(s.sessionTTL)
		if err := s.accounts.TouchSession(ctx, resolved.Session.ID, now, newExpiresAt, now); err != nil {
			return AuthState{}, err
		}
		state.Session.LastSeenAt = now
		state.Session.ExpiresAt = newExpiresAt
		state.Refreshed = true
	}
	return state, nil
}

// SessionActive reports whether sessionID still resolves to a live account.
func (s *Service) SessionActive(ctx context.Context, sessionID []byte) (bool, error) {
	if len(sessionID) == 0 {
		return false, nil
	}
	_, err := s.accounts.GetSessionUser(ctx, sessionID, s.now().UTC())
	if err != nil {
		if errors.Is(err, service.ErrUnauthenticated) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Logout deletes one session and closes any streams bound to it.
func (s *Service) Logout(ctx context.Context, sessionID []byte) error {
	if err := s.accounts.DeleteSession(ctx, sessionID); err != nil {
		return err
	}
	if s.revoker != nil {
		s.revoker.RevokeSession(ctx, sessionID)
	}
	return nil
}

// LogoutAll deletes every session for the user and closes their streams.
func (s *Service) LogoutAll(ctx context.Context, userID uuid.UUID) error {
	if err := s.accounts.DeleteSessionsForUser(ctx, userID); err != nil {
		return err
	}
	if s.revoker != nil {
		s.revoker.RevokeUserSessions(ctx, userID)
	}
	return nil
}

// Me loads the current user, linked identities, and display timezone.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (Me, error) {
	user, identities, err := s.accounts.GetAccount(ctx, userID)
	if err != nil {
		return Me{}, err
	}
	return Me{
		ID:         user.ID,
		Name:       user.Name,
		Email:      user.Email,
		Avatar:     user.Avatar,
		Identities: identities,
		Timezone:   user.Timezone,
	}, nil
}

// UpdateTimezone validates an IANA timezone name and persists it for weekly
// streak and recap boundaries. An empty timezone falls back to UTC.
func (s *Service) UpdateTimezone(ctx context.Context, userID uuid.UUID, timezone string) (Me, error) {
	timezone = strings.TrimSpace(timezone)
	if timezone == "" {
		timezone = "UTC"
	}
	if len(timezone) > 100 || timezone == "Local" {
		return Me{}, fmt.Errorf("%w: invalid timezone", service.ErrValidation)
	}
	location, err := time.LoadLocation(timezone)
	if err != nil || location == nil {
		return Me{}, fmt.Errorf("%w: invalid timezone", service.ErrValidation)
	}
	timezone = location.String()
	if err := s.accounts.UpdateTimezone(ctx, userID, timezone); err != nil {
		return Me{}, err
	}
	return s.Me(ctx, userID)
}

// DeleteAccount anonymizes the account after a fresh re-authentication check;
// the session must have been created by a recent sign-in.
func (s *Service) DeleteAccount(ctx context.Context, userID uuid.UUID, sessionCreatedAt time.Time) error {
	if err := service.PolicyError(s.policy.CanDeleteOwnAccount(userID, userID)); err != nil {
		return err
	}
	now := s.now().UTC()
	if sessionCreatedAt.IsZero() || now.Sub(sessionCreatedAt) > AccountReauthWindow {
		return service.ErrForbidden
	}
	auditEventID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	if err := s.accounts.DeleteAccount(ctx, userID, now, auditEventID); err != nil {
		return err
	}
	if s.revoker != nil {
		s.revoker.RevokeUserSessions(ctx, userID)
	}
	return nil
}
