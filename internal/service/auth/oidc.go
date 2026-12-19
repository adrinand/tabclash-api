package auth

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"golang.org/x/oauth2"
)

// OIDCProviderConfig configures one OIDC identity provider.
type OIDCProviderConfig struct {
	Name         string
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	Scopes       []string
	UseUserInfo  bool
}

// GoogleOIDCProviderConfig returns the Google OIDC provider configuration.
func GoogleOIDCProviderConfig(issuerURL, clientID, clientSecret, redirectURL string) OIDCProviderConfig {
	return OIDCProviderConfig{
		Name:         "google",
		IssuerURL:    issuerURL,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		Scopes:       []string{"openid", "email", "profile"},
	}
}

// SlackOIDCProviderConfig returns the Slack OIDC provider configuration using
// identity-only scopes and the Slack userinfo endpoint for profile claims.
func SlackOIDCProviderConfig(issuerURL, clientID, clientSecret, redirectURL string) OIDCProviderConfig {
	return OIDCProviderConfig{
		Name:         "slack",
		IssuerURL:    issuerURL,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		Scopes:       []string{"openid", "email", "profile"},
		UseUserInfo:  true,
	}
}

// OIDCProvider wraps discovery, authorization URL generation, token exchange,
// and ID token verification for one provider.
type OIDCProvider struct {
	name         string
	oauth2Config oauth2.Config
	provider     *oidc.Provider
	verifier     *oidc.IDTokenVerifier
	useUserInfo  bool
}

// NewOIDCProvider discovers the provider's endpoints and JWKS.
func NewOIDCProvider(ctx context.Context, cfg OIDCProviderConfig) (*OIDCProvider, error) {
	if cfg.Name == "" || cfg.IssuerURL == "" || cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURL == "" {
		return nil, fmt.Errorf("incomplete OIDC provider config for %q", cfg.Name)
	}
	provider, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("discover OIDC provider %q: %w", cfg.Name, err)
	}
	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "profile"}
	}
	return &OIDCProvider{
		name: cfg.Name,
		oauth2Config: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       scopes,
		},
		provider:    provider,
		verifier:    provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		useUserInfo: cfg.UseUserInfo,
	}, nil
}

func (p *OIDCProvider) authURL(state, nonce, codeVerifier string) string {
	return p.oauth2Config.AuthCodeURL(
		state,
		oauth2.S256ChallengeOption(codeVerifier),
		oidc.Nonce(nonce),
	)
}

func (p *OIDCProvider) exchange(ctx context.Context, code, codeVerifier string) (*oauth2.Token, error) {
	return p.oauth2Config.Exchange(ctx, code, oauth2.VerifierOption(codeVerifier))
}

func (p *OIDCProvider) verifyIDToken(ctx context.Context, rawIDToken string) (*oidc.IDToken, error) {
	return p.verifier.Verify(ctx, rawIDToken)
}

type oidcProfileClaims struct {
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	Picture       string `json:"picture"`
}

func (p *OIDCProvider) userInfo(ctx context.Context, token *oauth2.Token, subject string) (oidcProfileClaims, error) {
	if !p.useUserInfo || p.provider == nil {
		return oidcProfileClaims{}, nil
	}
	info, err := p.provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
	if err != nil {
		return oidcProfileClaims{}, err
	}
	if info.Subject != subject {
		return oidcProfileClaims{}, fmt.Errorf("userinfo subject mismatch")
	}
	var extra struct {
		Name    string `json:"name"`
		Picture string `json:"picture"`
	}
	if err := info.Claims(&extra); err != nil {
		return oidcProfileClaims{}, err
	}
	return oidcProfileClaims{
		Email:         info.Email,
		EmailVerified: info.EmailVerified,
		Name:          extra.Name,
		Picture:       extra.Picture,
	}, nil
}

// OIDCStateStore stores one-time OIDC state, PKCE verifier, and nonce values.
type OIDCStateStore interface {
	Put(state string, login OIDCLoginState)
	Consume(state string, now time.Time) (OIDCLoginState, bool)
}

// OIDCLoginState is the server-side state for one in-flight sign-in.
type OIDCLoginState struct {
	Provider     string
	CodeVerifier string
	Nonce        string
	ExpiresAt    time.Time
}

const defaultOIDCStateCapacity = 4096

type oidcStateEntry struct {
	key   string
	login OIDCLoginState
}

// MemoryOIDCStateStore is a bounded, one-time, expiring OIDC state store.
type MemoryOIDCStateStore struct {
	mu         sync.Mutex
	entries    map[string]*list.Element
	order      *list.List
	maxEntries int
	now        func() time.Time
}

// NewMemoryOIDCStateStore constructs an empty bounded state store.
func NewMemoryOIDCStateStore() *MemoryOIDCStateStore {
	return &MemoryOIDCStateStore{
		entries:    make(map[string]*list.Element),
		order:      list.New(),
		maxEntries: defaultOIDCStateCapacity,
		now:        time.Now,
	}
}

// Put stores login state, evicting expired entries from the front and the
// oldest entry when the bounded capacity is reached.
func (s *MemoryOIDCStateStore) Put(state string, login OIDCLoginState) {
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.order.Len() > 0 {
		front := s.order.Front()
		entry := front.Value.(*oidcStateEntry)
		if now.Before(entry.login.ExpiresAt) {
			break
		}
		s.order.Remove(front)
		delete(s.entries, entry.key)
	}
	if existing, ok := s.entries[state]; ok {
		existing.Value.(*oidcStateEntry).login = login
		s.order.MoveToBack(existing)
		return
	}
	if s.maxEntries > 0 && s.order.Len() >= s.maxEntries {
		front := s.order.Front()
		if front != nil {
			entry := front.Value.(*oidcStateEntry)
			s.order.Remove(front)
			delete(s.entries, entry.key)
		}
	}
	entry := &oidcStateEntry{key: state, login: login}
	s.entries[state] = s.order.PushBack(entry)
}

// Consume atomically returns and deletes unexpired state.
func (s *MemoryOIDCStateStore) Consume(state string, now time.Time) (OIDCLoginState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.entries[state]
	if !ok {
		return OIDCLoginState{}, false
	}
	delete(s.entries, state)
	s.order.Remove(elem)
	entry := elem.Value.(*oidcStateEntry)
	if !now.Before(entry.login.ExpiresAt) {
		return OIDCLoginState{}, false
	}
	return entry.login, true
}

// OIDCStore persists identities, users, and merge tokens for OIDC sign-in.
type OIDCStore interface {
	FindUserByIdentity(ctx context.Context, provider, subject string) (service.User, bool, error)
	FindUserByEmail(ctx context.Context, email string) (service.User, bool, error)
	CreateUserWithIdentity(ctx context.Context, userID, identityID uuid.UUID, name, email string, avatar *string, provider, subject string) error
	CreateMergeToken(ctx context.Context, id uuid.UUID, tokenHash []byte, provider, subject string, targetUserID uuid.UUID, createdAt, expiresAt time.Time) error
	ConfirmMerge(ctx context.Context, tokenHash []byte, identityID uuid.UUID, now time.Time, sessionID []byte, sessionExpiresAt time.Time) (uuid.UUID, error)
	DeclineMerge(ctx context.Context, tokenHash []byte, now time.Time) error
}

// OIDCService handles OIDC sign-in starts and callbacks.
type OIDCService struct {
	store     OIDCStore
	sessions  *Service
	providers map[string]*OIDCProvider
	states    OIDCStateStore
	now       func() time.Time
	random    io.Reader
}

// NewOIDCService constructs an OIDCService.
func NewOIDCService(store OIDCStore, sessions *Service, providers map[string]*OIDCProvider, states OIDCStateStore) *OIDCService {
	if states == nil {
		states = NewMemoryOIDCStateStore()
	}
	return &OIDCService{
		store:     store,
		sessions:  sessions,
		providers: providers,
		states:    states,
		now:       time.Now,
		random:    rand.Reader,
	}
}

func (s *OIDCService) provider(name string) (*OIDCProvider, error) {
	switch name {
	case "google", "slack":
	default:
		return nil, service.ErrNotFound
	}
	provider := s.providers[name]
	if provider == nil {
		return nil, service.ErrUnavailable
	}
	return provider, nil
}

func (s *OIDCService) randomToken() (string, error) {
	return generateRawToken(s.random)
}

// Start creates state, PKCE verifier, and nonce, stores them server-side, and
// returns the provider authorization URL plus the state for the browser cookie.
func (s *OIDCService) Start(_ context.Context, providerName string) (string, string, error) {
	provider, err := s.provider(providerName)
	if err != nil {
		return "", "", err
	}
	state, err := s.randomToken()
	if err != nil {
		return "", "", err
	}
	nonce, err := s.randomToken()
	if err != nil {
		return "", "", err
	}
	codeVerifier, err := s.randomToken()
	if err != nil {
		return "", "", err
	}
	now := s.now().UTC()
	s.states.Put(state, OIDCLoginState{
		Provider:     providerName,
		CodeVerifier: codeVerifier,
		Nonce:        nonce,
		ExpiresAt:    now.Add(service.OIDCStateTTL),
	})
	return provider.authURL(state, nonce, codeVerifier), state, nil
}

// Callback consumes the login state, exchanges the code with PKCE, verifies
// the ID token, and either creates a session or starts a confirmed merge.
func (s *OIDCService) Callback(ctx context.Context, providerName, code, state string) (service.OIDCLoginResult, error) {
	provider, err := s.provider(providerName)
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	if strings.TrimSpace(code) == "" || strings.TrimSpace(state) == "" {
		return service.OIDCLoginResult{}, fmt.Errorf("%w: missing code or state", service.ErrValidation)
	}
	loginState, ok := s.states.Consume(state, s.now().UTC())
	if !ok || loginState.Provider != providerName {
		return service.OIDCLoginResult{}, fmt.Errorf("%w: invalid or expired state", service.ErrValidation)
	}

	oauthToken, err := provider.exchange(ctx, code, loginState.CodeVerifier)
	if err != nil {
		return service.OIDCLoginResult{}, oidcProviderError(err, "token exchange failed")
	}
	rawIDToken, ok := oauthToken.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return service.OIDCLoginResult{}, fmt.Errorf("%w: missing id_token", service.ErrValidation)
	}
	idToken, err := provider.verifyIDToken(ctx, rawIDToken)
	if err != nil {
		return service.OIDCLoginResult{}, oidcProviderError(err, "id_token verification failed")
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(loginState.Nonce)) != 1 {
		return service.OIDCLoginResult{}, fmt.Errorf("%w: nonce mismatch", service.ErrValidation)
	}

	var claims oidcProfileClaims
	if err := idToken.Claims(&claims); err != nil {
		return service.OIDCLoginResult{}, fmt.Errorf("%w: invalid claims", service.ErrValidation)
	}
	if provider.useUserInfo {
		info, err := provider.userInfo(ctx, oauthToken, idToken.Subject)
		if err != nil {
			return service.OIDCLoginResult{}, oidcProviderError(err, "userinfo failed")
		}
		claims = info
	}
	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if !claims.EmailVerified || email == "" || idToken.Subject == "" {
		return service.OIDCLoginResult{}, fmt.Errorf("%w: verified email required", service.ErrValidation)
	}

	if user, found, err := s.store.FindUserByIdentity(ctx, provider.name, idToken.Subject); err != nil {
		return service.OIDCLoginResult{}, err
	} else if found {
		return s.issueSession(ctx, user.ID)
	}

	if user, found, err := s.store.FindUserByEmail(ctx, email); err != nil {
		return service.OIDCLoginResult{}, err
	} else if found {
		return s.pendingMerge(ctx, provider.name, idToken.Subject, user.ID, email)
	}

	userID, err := uuid.NewV7()
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	identityID, err := uuid.NewV7()
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	name := strings.TrimSpace(claims.Name)
	if name == "" {
		name = email
		if at := strings.IndexByte(email, '@'); at > 0 {
			name = email[:at]
		}
	}
	var avatar *string
	if picture := strings.TrimSpace(claims.Picture); picture != "" {
		avatar = &picture
	}
	if err := s.store.CreateUserWithIdentity(ctx, userID, identityID, name, email, avatar, provider.name, idToken.Subject); err != nil {
		if errors.Is(err, service.ErrConflict) {
			if user, found, lookupErr := s.store.FindUserByIdentity(ctx, provider.name, idToken.Subject); lookupErr == nil && found {
				return s.issueSession(ctx, user.ID)
			}
			if user, found, lookupErr := s.store.FindUserByEmail(ctx, email); lookupErr == nil && found {
				return s.pendingMerge(ctx, provider.name, idToken.Subject, user.ID, email)
			}
		}
		return service.OIDCLoginResult{}, err
	}
	return s.issueSession(ctx, userID)
}

func oidcProviderError(err error, message string) error {
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) && retrieveErr.Response != nil && retrieveErr.Response.StatusCode >= 500 {
		return fmt.Errorf("%w: %s", service.ErrUnavailable, message)
	}
	var netErr net.Error
	var urlErr *url.Error
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.As(err, &netErr) || errors.As(err, &urlErr) {
		return fmt.Errorf("%w: %s", service.ErrUnavailable, message)
	}
	return fmt.Errorf("%w: %s", service.ErrValidation, message)
}

func (s *OIDCService) issueSession(ctx context.Context, userID uuid.UUID) (service.OIDCLoginResult, error) {
	rawToken, expiresAt, err := s.sessions.CreateSession(ctx, userID)
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	return service.OIDCLoginResult{SessionToken: rawToken, SessionExpiresAt: expiresAt}, nil
}

func (s *OIDCService) pendingMerge(ctx context.Context, provider, subject string, targetUserID uuid.UUID, email string) (service.OIDCLoginResult, error) {
	rawToken, err := s.randomToken()
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	now := s.now().UTC()
	expiresAt := now.Add(service.MergeTokenTTL)
	if err := s.store.CreateMergeToken(ctx, id, HashToken(rawToken), provider, subject, targetUserID, now, expiresAt); err != nil {
		return service.OIDCLoginResult{}, err
	}
	return service.OIDCLoginResult{MergeToken: rawToken, MergeEmail: email}, nil
}

// ConfirmMerge consumes a single-use merge token, attaches its provider
// identity to the bound target account, and issues a new session in the same
// store transaction so a failed session write cannot strand the token.
func (s *OIDCService) ConfirmMerge(ctx context.Context, rawToken string) (service.OIDCLoginResult, error) {
	tokenHash, err := parseMergeToken(rawToken)
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	identityID, err := uuid.NewV7()
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	now := s.now().UTC()
	rawSessionToken, sessionID, sessionExpiresAt, err := s.sessions.prepareSession(now)
	if err != nil {
		return service.OIDCLoginResult{}, err
	}
	if _, err := s.store.ConfirmMerge(ctx, tokenHash, identityID, now, sessionID, sessionExpiresAt); err != nil {
		return service.OIDCLoginResult{}, err
	}
	return service.OIDCLoginResult{SessionToken: rawSessionToken, SessionExpiresAt: sessionExpiresAt}, nil
}

// DeclineMerge discards a valid single-use merge token without touching the
// existing account.
func (s *OIDCService) DeclineMerge(ctx context.Context, rawToken string) error {
	tokenHash, err := parseMergeToken(rawToken)
	if err != nil {
		return err
	}
	return s.store.DeclineMerge(ctx, tokenHash, s.now().UTC())
}
