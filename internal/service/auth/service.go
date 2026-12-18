// Package auth implements session, account, and OIDC business logic.
package auth

import (
	"context"
	"crypto/rand"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
)

// AccountsStore is the persistence contract consumed by auth services.
type AccountsStore interface {
	CreateSession(ctx context.Context, id []byte, userID uuid.UUID, createdAt, expiresAt time.Time) error
	GetSessionUser(ctx context.Context, id []byte, now time.Time) (service.SessionUser, error)
	TouchSession(ctx context.Context, id []byte, lastSeenAt, expiresAt, now time.Time) error
	DeleteSession(ctx context.Context, id []byte) error
	DeleteSessionsForUser(ctx context.Context, userID uuid.UUID) error
	GetAccount(ctx context.Context, userID uuid.UUID) (service.User, []service.Identity, error)
	UpdateLeaderboardOptIn(ctx context.Context, userID uuid.UUID, optIn bool) error
}

// PlacementService is the placement progress behavior consumed by account
// views.
type PlacementService interface {
	Progress(ctx context.Context, userID uuid.UUID) ([]service.PlacementProgress, error)
}

// Service manages sessions and account operations.
type Service struct {
	accounts        AccountsStore
	placement       PlacementService
	sessionTTL      time.Duration
	refreshInterval time.Duration
	now             func() time.Time
	random          io.Reader
}

// NewService constructs a Service with the configured session lifetime and
// sliding-refresh interval.
func NewService(accounts AccountsStore, placement PlacementService, sessionTTL, refreshInterval time.Duration) *Service {
	return &Service{
		accounts:        accounts,
		placement:       placement,
		sessionTTL:      sessionTTL,
		refreshInterval: refreshInterval,
		now:             time.Now,
		random:          rand.Reader,
	}
}

// CreateSession issues a new opaque session token for userID and returns the
// raw token and its expiry. Only the token hash is stored server-side.
func (s *Service) CreateSession(ctx context.Context, userID uuid.UUID) (string, time.Time, error) {
	rawToken, err := generateRawToken(s.random)
	if err != nil {
		return "", time.Time{}, err
	}
	now := s.now().UTC()
	expiresAt := now.Add(s.sessionTTL)
	if err := s.accounts.CreateSession(ctx, HashToken(rawToken), userID, now, expiresAt); err != nil {
		return "", time.Time{}, err
	}
	return rawToken, expiresAt, nil
}

// Authenticate resolves a raw session token to a user, rejects expired or
// revoked sessions, and slides expiry at most once per refresh interval.
func (s *Service) Authenticate(ctx context.Context, rawToken string) (service.AuthState, error) {
	sessionID, err := parseSessionToken(rawToken)
	if err != nil {
		return service.AuthState{}, service.ErrUnauthenticated
	}
	now := s.now().UTC()
	resolved, err := s.accounts.GetSessionUser(ctx, sessionID, now)
	if err != nil {
		return service.AuthState{}, err
	}

	state := service.AuthState{
		Session: resolved.Session,
		User:    resolved.User,
	}
	if !now.Before(resolved.Session.LastSeenAt.Add(s.refreshInterval)) {
		newExpiresAt := now.Add(s.sessionTTL)
		if err := s.accounts.TouchSession(ctx, resolved.Session.ID, now, newExpiresAt, now); err != nil {
			return service.AuthState{}, err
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
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (service.Me, error) {
	user, identities, err := s.accounts.GetAccount(ctx, userID)
	if err != nil {
		return service.Me{}, err
	}
	placement, err := s.placement.Progress(ctx, userID)
	if err != nil {
		return service.Me{}, err
	}
	return service.Me{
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
func (s *Service) UpdateLeaderboardOptIn(ctx context.Context, userID uuid.UUID, optIn bool) (service.Me, error) {
	if err := s.accounts.UpdateLeaderboardOptIn(ctx, userID, optIn); err != nil {
		return service.Me{}, err
	}
	return s.Me(ctx, userID)
}
