// Package auth implements session, account, and OIDC business logic.
package auth

import (
	"context"
	"crypto/rand"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/placement"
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
	UpdateLeaderboardOptIn(ctx context.Context, userID uuid.UUID, optIn bool) error
	DeleteAccount(ctx context.Context, userID uuid.UUID, deletedAt time.Time, auditEventID uuid.UUID) error
}

// PlacementService is the placement progress behavior consumed by account
// views.
type PlacementService interface {
	Progress(ctx context.Context, userID uuid.UUID) ([]placement.PlacementProgress, error)
}

// PolicyService is the authorization behavior consumed by auth services.
type PolicyService interface {
	CanDeleteOwnAccount(actorID, targetID uuid.UUID) policy.Decision
}

// SessionService is the session behavior consumed by OIDC sign-in.
type SessionService interface {
	CreateSession(ctx context.Context, userID uuid.UUID) (string, time.Time, error)
	PrepareSession(now time.Time) (rawToken string, id []byte, expiresAt time.Time, err error)
}

var (
	_ PlacementService = (*placement.Service)(nil)
	_ PolicyService    = (*policy.PolicyService)(nil)
	_ SessionService   = (*Service)(nil)
)

// Service manages sessions and account operations.
type Service struct {
	accounts        AccountsStore
	placement       PlacementService
	policy          PolicyService
	sessionTTL      time.Duration
	refreshInterval time.Duration
	now             func() time.Time
	random          io.Reader
}

// NewService constructs a Service with its dependencies, session lifetime, and
// sliding-refresh interval.
func NewService(accounts AccountsStore, placement PlacementService, policyService PolicyService, sessionTTL, refreshInterval time.Duration) *Service {
	return &Service{
		accounts:        accounts,
		placement:       placement,
		policy:          policyService,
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

// PrepareSession generates a raw session token, its stored hash, and expiry
// without persisting the session. OIDC merge confirmation uses it to create the
// session row in the same store transaction as the merge.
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

// Logout deletes one session.
func (s *Service) Logout(ctx context.Context, sessionID []byte) error {
	return s.accounts.DeleteSession(ctx, sessionID)
}

// LogoutAll deletes every session for the user.
func (s *Service) LogoutAll(ctx context.Context, userID uuid.UUID) error {
	return s.accounts.DeleteSessionsForUser(ctx, userID)
}

// Me loads the current user, linked identities, and placement progress.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (Me, error) {
	user, identities, err := s.accounts.GetAccount(ctx, userID)
	if err != nil {
		return Me{}, err
	}
	placement, err := s.placement.Progress(ctx, userID)
	if err != nil {
		return Me{}, err
	}
	return Me{
		ID:                 user.ID,
		Name:               user.Name,
		Email:              user.Email,
		Avatar:             user.Avatar,
		Identities:         identities,
		LeaderboardOptIn:   user.LeaderboardOptIn,
		GeneralBoardStatus: user.GeneralBoardStatus,
		IsPlatformAdmin:    user.IsPlatformAdmin,
		Placement:          placement,
	}, nil
}

// UpdateLeaderboardOptIn persists the opt-in flag without touching ratings
// and returns the updated account view.
func (s *Service) UpdateLeaderboardOptIn(ctx context.Context, userID uuid.UUID, optIn bool) (Me, error) {
	if err := s.accounts.UpdateLeaderboardOptIn(ctx, userID, optIn); err != nil {
		return Me{}, err
	}
	return s.Me(ctx, userID)
}

// DeleteAccount anonymizes the user's own account after a fresh
// re-authentication check. The explicit confirmation step lives in the client
// UI, matching the no-body DELETE contract. The session must have been created
// by a recent sign-in.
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
	return s.accounts.DeleteAccount(ctx, userID, now, auditEventID)
}
