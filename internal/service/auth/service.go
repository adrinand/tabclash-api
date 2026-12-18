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

// RatingsStore is the read contract for rating-derived account progress.
type RatingsStore interface {
	PlacementCounts(ctx context.Context, userID uuid.UUID) ([]service.PlacementCount, error)
}

const (
	// PlacementMatchesRequired is the number of valid non-excluded matches
	// needed to complete general-board placement in a sport and format.
	PlacementMatchesRequired = 10
	// PlacementOpponentsRequired is the number of distinct opponents needed to
	// complete general-board placement in a sport and format.
	PlacementOpponentsRequired = 5
)

var placementCombinations = []struct {
	sport  string
	format string
}{
	{sport: "foosball", format: "singles"},
	{sport: "foosball", format: "doubles"},
	{sport: "table_tennis", format: "singles"},
	{sport: "table_tennis", format: "doubles"},
}

// Service manages sessions and account operations.
type Service struct {
	accounts        AccountsStore
	ratings         RatingsStore
	sessionTTL      time.Duration
	refreshInterval time.Duration
	now             func() time.Time
	random          io.Reader
}

// NewService constructs a Service with the configured session lifetime and
// sliding-refresh interval.
func NewService(accounts AccountsStore, ratings RatingsStore, sessionTTL, refreshInterval time.Duration) *Service {
	return &Service{
		accounts:        accounts,
		ratings:         ratings,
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
	counts, err := s.ratings.PlacementCounts(ctx, userID)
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
		Placement:          placementProgress(counts),
	}, nil
}

func placementProgress(counts []service.PlacementCount) []service.PlacementProgress {
	type progressKey struct {
		sport  string
		format string
	}
	byKey := make(map[progressKey]service.PlacementCount, len(counts))
	for _, count := range counts {
		byKey[progressKey{sport: count.Sport, format: count.Format}] = count
	}

	placement := make([]service.PlacementProgress, 0, len(placementCombinations))
	for _, combination := range placementCombinations {
		count := byKey[progressKey{sport: combination.sport, format: combination.format}]
		placement = append(placement, service.PlacementProgress{
			Sport:             combination.sport,
			Format:            combination.format,
			Matches:           count.Matches,
			Opponents:         count.Opponents,
			MatchesRequired:   PlacementMatchesRequired,
			OpponentsRequired: PlacementOpponentsRequired,
			Placed:            count.Matches >= PlacementMatchesRequired && count.Opponents >= PlacementOpponentsRequired,
		})
	}
	return placement
}

// UpdateLeaderboardOptIn persists the opt-in flag without touching ratings
// and returns the updated account view.
func (s *Service) UpdateLeaderboardOptIn(ctx context.Context, userID uuid.UUID, optIn bool) (service.Me, error) {
	if err := s.accounts.UpdateLeaderboardOptIn(ctx, userID, optIn); err != nil {
		return service.Me{}, err
	}
	return s.Me(ctx, userID)
}
