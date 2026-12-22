package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	svcroot "github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

type mockOIDCProvider struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string

	mu                sync.Mutex
	claims            map[string]any
	userInfo          map[string]any
	tokenStatus       int
	idTokenOverride   string
	expectedCode      string
	expectedChallenge string
	expectedRedirect  string
	lastTokenForm     url.Values
	tokenRequests     int
	userInfoRequests  int
}

func newMockOIDCProvider(t *testing.T) *mockOIDCProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	mock := &mockOIDCProvider{
		key:              key,
		kid:              "test-key",
		claims:           map[string]any{},
		userInfo:         map[string]any{},
		tokenStatus:      http.StatusOK,
		expectedCode:     "code-1",
		expectedRedirect: "http://localhost:5173/auth/callback/google",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                mock.server.URL,
			"authorization_endpoint":                mock.server.URL + "/authorize",
			"token_endpoint":                        mock.server.URL + "/token",
			"userinfo_endpoint":                     mock.server.URL + "/userinfo",
			"jwks_uri":                              mock.server.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer access-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mock.mu.Lock()
		mock.userInfoRequests++
		body := make(map[string]any, len(mock.userInfo))
		for key, value := range mock.userInfo {
			body[key] = value
		}
		mock.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		jwks := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
			Key:       &mock.key.PublicKey,
			KeyID:     mock.kid,
			Algorithm: "RS256",
			Use:       "sig",
		}}}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwks)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mock.mu.Lock()
		mock.tokenRequests++
		mock.lastTokenForm = r.PostForm
		status := mock.tokenStatus
		override := mock.idTokenOverride
		claims := make(map[string]any, len(mock.claims))
		for key, value := range mock.claims {
			claims[key] = value
		}
		challenge := mock.expectedChallenge
		redirect := mock.expectedRedirect
		expectedCode := mock.expectedCode
		mock.mu.Unlock()

		if status != http.StatusOK {
			http.Error(w, "token error", status)
			return
		}
		if r.PostForm.Get("grant_type") != "authorization_code" ||
			r.PostForm.Get("code") != expectedCode ||
			r.PostForm.Get("redirect_uri") != redirect {
			http.Error(w, "invalid token request", http.StatusBadRequest)
			return
		}
		if challenge != "" && oauth2.S256ChallengeFromVerifier(r.PostForm.Get("code_verifier")) != challenge {
			http.Error(w, "invalid PKCE verifier", http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		idToken := override
		if idToken == "" {
			idToken = mock.signIDToken(t, claims)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-token",
			"token_type":   "Bearer",
			"expires_in":   3600,
			"id_token":     idToken,
		})
	})
	mock.server = httptest.NewServer(mux)
	t.Cleanup(mock.server.Close)
	return mock
}

func (m *mockOIDCProvider) signIDToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	return m.signIDTokenWithKey(t, m.key, claims)
}

func (m *mockOIDCProvider) signIDTokenWithKey(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal ID token claims: %v", err)
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", m.kid),
	)
	if err != nil {
		t.Fatalf("create signer: %v", err)
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatalf("sign ID token: %v", err)
	}
	compact, err := jws.CompactSerialize()
	if err != nil {
		t.Fatalf("serialize ID token: %v", err)
	}
	return compact
}

func (m *mockOIDCProvider) setTokenBehavior(claims map[string]any, challenge, redirect string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claims = claims
	m.expectedChallenge = challenge
	m.expectedRedirect = redirect
}

func (m *mockOIDCProvider) tokenRequestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokenRequests
}

func (m *mockOIDCProvider) lastTokenFormValue(key string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastTokenForm.Get(key)
}

func (m *mockOIDCProvider) setUserInfo(claims map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.userInfo = claims
}

func (m *mockOIDCProvider) userInfoRequestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.userInfoRequests
}

type fakeOIDCStore struct {
	mu               sync.Mutex
	users            map[uuid.UUID]User
	identities       map[string]uuid.UUID
	emailToUser      map[string]uuid.UUID
	createCalls      int
	createErr        error
	confirmCalls     int
	declineCalls     int
	sessionCalls     int
	sessionID        []byte
	sessionUserID    uuid.UUID
	sessionCreatedAt time.Time
	sessionExpiresAt time.Time
	mergeTokens      []mergeTokenRecord
}

type mergeTokenRecord struct {
	id           uuid.UUID
	tokenHash    []byte
	provider     string
	subject      string
	targetUserID uuid.UUID
	createdAt    time.Time
	expiresAt    time.Time
}

func newFakeOIDCStore() *fakeOIDCStore {
	return &fakeOIDCStore{
		users:       make(map[uuid.UUID]User),
		identities:  make(map[string]uuid.UUID),
		emailToUser: make(map[string]uuid.UUID),
	}
}

func identityKey(provider, subject string) string { return provider + "|" + subject }

func (f *fakeOIDCStore) addUser(user User) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.users[user.ID] = user
	if user.Email != nil {
		f.emailToUser[*user.Email] = user.ID
	}
}

func (f *fakeOIDCStore) FindUserByIdentity(_ context.Context, provider, subject string) (User, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	userID, ok := f.identities[identityKey(provider, subject)]
	if !ok {
		return User{}, false, nil
	}
	user, ok := f.users[userID]
	return user, ok, nil
}

func (f *fakeOIDCStore) FindUserByEmail(_ context.Context, email string) (User, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	userID, ok := f.emailToUser[email]
	if !ok {
		return User{}, false, nil
	}
	user, ok := f.users[userID]
	return user, ok, nil
}

func (f *fakeOIDCStore) CreateUserWithIdentity(_ context.Context, userID, identityID uuid.UUID, name, email string, avatar *string, provider, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalls++
	if f.createErr != nil {
		return f.createErr
	}
	_ = identityID
	user := User{ID: userID, Name: name, Email: &email, Avatar: avatar, GeneralBoardStatus: "eligible"}
	f.users[userID] = user
	f.emailToUser[email] = userID
	f.identities[identityKey(provider, subject)] = userID
	return nil
}

func (f *fakeOIDCStore) CreateMergeToken(_ context.Context, id uuid.UUID, tokenHash []byte, provider, subject string, targetUserID uuid.UUID, createdAt, expiresAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mergeTokens = append(f.mergeTokens, mergeTokenRecord{
		id:           id,
		tokenHash:    append([]byte(nil), tokenHash...),
		provider:     provider,
		subject:      subject,
		targetUserID: targetUserID,
		createdAt:    createdAt,
		expiresAt:    expiresAt,
	})
	return nil
}

func (f *fakeOIDCStore) findMergeToken(tokenHash []byte) int {
	for i, record := range f.mergeTokens {
		if string(record.tokenHash) == string(tokenHash) {
			return i
		}
	}
	return -1
}

func (f *fakeOIDCStore) ConfirmMerge(_ context.Context, tokenHash []byte, identityID uuid.UUID, now time.Time, sessionID []byte, sessionExpiresAt time.Time) (uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.confirmCalls++
	index := f.findMergeToken(tokenHash)
	if index < 0 {
		return uuid.Nil, svcroot.ErrValidation
	}
	record := f.mergeTokens[index]
	if !now.Before(record.expiresAt) {
		return uuid.Nil, svcroot.ErrValidation
	}
	if _, exists := f.users[record.targetUserID]; !exists {
		return uuid.Nil, svcroot.ErrValidation
	}
	key := identityKey(record.provider, record.subject)
	if existing, linked := f.identities[key]; linked && existing != record.targetUserID {
		return uuid.Nil, svcroot.ErrConflict
	}
	if len(sessionID) != SessionTokenBytes || !sessionExpiresAt.After(now) {
		return uuid.Nil, fmt.Errorf("invalid session")
	}
	_ = identityID
	f.identities[key] = record.targetUserID
	f.mergeTokens = append(f.mergeTokens[:index], f.mergeTokens[index+1:]...)
	f.sessionCalls++
	f.sessionID = append([]byte(nil), sessionID...)
	f.sessionUserID = record.targetUserID
	f.sessionCreatedAt = now
	f.sessionExpiresAt = sessionExpiresAt
	return record.targetUserID, nil
}

func (f *fakeOIDCStore) DeclineMerge(_ context.Context, tokenHash []byte, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.declineCalls++
	index := f.findMergeToken(tokenHash)
	if index < 0 {
		return svcroot.ErrValidation
	}
	if !now.Before(f.mergeTokens[index].expiresAt) {
		return svcroot.ErrValidation
	}
	f.mergeTokens = append(f.mergeTokens[:index], f.mergeTokens[index+1:]...)
	return nil
}

func (m *mockOIDCProvider) providerConfig(clientID, clientSecret, redirectURL string) OIDCProviderConfig {
	return m.namedProviderConfig("google", clientID, clientSecret, redirectURL, false)
}

func (m *mockOIDCProvider) namedProviderConfig(name, clientID, clientSecret, redirectURL string, useUserInfo bool) OIDCProviderConfig {
	return OIDCProviderConfig{
		Name:         name,
		IssuerURL:    m.server.URL,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURL,
		Scopes:       []string{"openid", "email", "profile"},
		UseUserInfo:  useUserInfo,
	}
}

func newOIDCTestService(t *testing.T, mock *mockOIDCProvider, oidcStore *fakeOIDCStore) (*OIDCService, *fakeAccountsStore) {
	t.Helper()
	provider, err := NewOIDCProvider(context.Background(), mock.providerConfig("client-1", "secret-1", "http://localhost:5173/auth/callback/google"))
	if err != nil {
		t.Fatalf("NewOIDCProvider() error = %v", err)
	}
	sessionStore := &fakeAccountsStore{}
	sessions := NewService(sessionStore, &fakePlacementService{}, policy.NewPolicyService(), 720*time.Hour, time.Hour)
	service := NewOIDCService(oidcStore, sessions, map[string]OIDCProviderClient{"google": provider}, NewMemoryOIDCStateStore())
	return service, sessionStore
}

func newSlackOIDCTestService(t *testing.T, mock *mockOIDCProvider, oidcStore *fakeOIDCStore) (*OIDCService, *fakeAccountsStore) {
	t.Helper()
	provider, err := NewOIDCProvider(context.Background(), mock.namedProviderConfig("slack", "client-1", "secret-1", "http://localhost:5173/auth/callback/slack", true))
	if err != nil {
		t.Fatalf("NewOIDCProvider() error = %v", err)
	}
	sessionStore := &fakeAccountsStore{}
	sessions := NewService(sessionStore, &fakePlacementService{}, policy.NewPolicyService(), 720*time.Hour, time.Hour)
	service := NewOIDCService(oidcStore, sessions, map[string]OIDCProviderClient{"slack": provider}, NewMemoryOIDCStateStore())
	return service, sessionStore
}

func startAndSetChallenge(t *testing.T, mock *mockOIDCProvider, service *OIDCService, provider string) (*url.URL, string, string) {
	t.Helper()
	authURL, state, err := service.Start(context.Background(), provider)
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse auth URL: %v", err)
	}
	query := parsed.Query()
	nonce := query.Get("nonce")
	redirect := "http://localhost:5173/auth/callback/google"
	if provider == "slack" {
		redirect = "http://localhost:5173/auth/callback/slack"
	}
	mock.mu.Lock()
	mock.expectedChallenge = query.Get("code_challenge")
	mock.expectedRedirect = redirect
	mock.mu.Unlock()
	return parsed, state, nonce
}

func baseClaims(mock *mockOIDCProvider, subject, email, nonce string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":            mock.server.URL,
		"aud":            "client-1",
		"sub":            subject,
		"email":          email,
		"email_verified": true,
		"name":           "Ana",
		"picture":        "https://example.com/avatar.png",
		"nonce":          nonce,
		"iat":            now.Unix(),
		"exp":            now.Add(time.Hour).Unix(),
	}
}

func TestOIDCStartBuildsPKCEAuthorizationURL(t *testing.T) {
	mock := newMockOIDCProvider(t)
	service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())

	parsed, state, nonce := startAndSetChallenge(t, mock, service, "google")
	if parsed.Path != "/authorize" {
		t.Errorf("authorization path = %q, want /authorize", parsed.Path)
	}
	query := parsed.Query()
	wantParams := map[string]string{
		"client_id":             "client-1",
		"redirect_uri":          "http://localhost:5173/auth/callback/google",
		"response_type":         "code",
		"code_challenge_method": "S256",
	}
	for key, want := range wantParams {
		if got := query.Get(key); got != want {
			t.Errorf("query %s = %q, want %q", key, got, want)
		}
	}
	if query.Get("scope") != "openid email profile" {
		t.Errorf("scope = %q, want openid email profile", query.Get("scope"))
	}
	if query.Get("code_challenge") == "" || state == "" || nonce == "" {
		t.Errorf("missing challenge/state/nonce in %q", parsed.String())
	}
	if state == nonce || query.Get("code_challenge") == state {
		t.Error("state, nonce, and challenge must be distinct")
	}

	if _, _, err := service.Start(context.Background(), "github"); !errors.Is(err, svcroot.ErrNotFound) {
		t.Errorf("Start(unknown) error = %v, want svcroot.ErrNotFound", err)
	}
	disabled := NewOIDCService(newFakeOIDCStore(), NewService(&fakeAccountsStore{}, &fakePlacementService{}, policy.NewPolicyService(), time.Hour, time.Minute), nil, NewMemoryOIDCStateStore())
	if _, _, err := disabled.Start(context.Background(), "google"); !errors.Is(err, svcroot.ErrUnavailable) {
		t.Errorf("Start(disabled) error = %v, want svcroot.ErrUnavailable", err)
	}
}

func TestOIDCCallbackCreatesUserAndIssuesSession(t *testing.T) {
	mock := newMockOIDCProvider(t)
	oidcStore := newFakeOIDCStore()
	service, sessionStore := newOIDCTestService(t, mock, oidcStore)

	_, state, nonce := startAndSetChallenge(t, mock, service, "google")
	mock.setTokenBehavior(baseClaims(mock, "sub-1", "Ana@Example.com", nonce), mock.expectedChallenge, "http://localhost:5173/auth/callback/google")

	result, err := service.Callback(context.Background(), "google", "code-1", state)
	if err != nil {
		t.Fatalf("Callback() error = %v", err)
	}
	if result.PendingMerge() || result.SessionToken == "" || result.SessionExpiresAt.IsZero() {
		t.Fatalf("result = %+v, want session", result)
	}
	if got := mock.tokenRequestCount(); got != 1 {
		t.Errorf("token requests = %d, want 1", got)
	}
	if got := mock.lastTokenFormValue("code_verifier"); got == "" {
		t.Error("token exchange did not send PKCE code_verifier")
	}
	if len(oidcStore.users) != 1 || len(oidcStore.identities) != 1 {
		t.Fatalf("users/identities = %d/%d, want 1/1", len(oidcStore.users), len(oidcStore.identities))
	}
	created := oidcStore.users[sessionStore.createdUserID]
	if created.Name != "Ana" || created.Email == nil || *created.Email != "ana@example.com" {
		t.Errorf("created user = %+v", created)
	}
	if created.Avatar == nil || *created.Avatar != "https://example.com/avatar.png" {
		t.Errorf("created avatar = %v", created.Avatar)
	}
	identityUser := oidcStore.identities[identityKey("google", "sub-1")]
	if identityUser != created.ID {
		t.Errorf("identity user = %v, want %v", identityUser, created.ID)
	}
	if sessionStore.createdUserID != created.ID {
		t.Errorf("session user = %v, want %v", sessionStore.createdUserID, created.ID)
	}
}

func TestOIDCCallbackExistingIdentityReusesUser(t *testing.T) {
	mock := newMockOIDCProvider(t)
	oidcStore := newFakeOIDCStore()
	service, sessionStore := newOIDCTestService(t, mock, oidcStore)

	_, state, nonce := startAndSetChallenge(t, mock, service, "google")
	mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, "http://localhost:5173/auth/callback/google")
	if _, err := service.Callback(context.Background(), "google", "code-1", state); err != nil {
		t.Fatalf("first Callback() error = %v", err)
	}
	firstUserID := sessionStore.createdUserID

	_, state, nonce = startAndSetChallenge(t, mock, service, "google")
	mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, "http://localhost:5173/auth/callback/google")
	result, err := service.Callback(context.Background(), "google", "code-1", state)
	if err != nil {
		t.Fatalf("second Callback() error = %v", err)
	}
	if result.SessionToken == "" || result.PendingMerge() {
		t.Fatalf("second result = %+v, want session", result)
	}
	if oidcStore.createCalls != 1 {
		t.Errorf("create calls = %d, want 1", oidcStore.createCalls)
	}
	if sessionStore.createdUserID != firstUserID {
		t.Errorf("session user = %v, want existing %v", sessionStore.createdUserID, firstUserID)
	}
}

func TestOIDCCallbackExistingEmailStartsPendingMerge(t *testing.T) {
	mock := newMockOIDCProvider(t)
	oidcStore := newFakeOIDCStore()
	existingID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	existingEmail := "ana@example.com"
	oidcStore.addUser(User{ID: existingID, Name: "Ana", Email: &existingEmail})
	service, sessionStore := newOIDCTestService(t, mock, oidcStore)

	_, state, nonce := startAndSetChallenge(t, mock, service, "google")
	mock.setTokenBehavior(baseClaims(mock, "new-sub", "Ana@Example.com", nonce), mock.expectedChallenge, "http://localhost:5173/auth/callback/google")

	result, err := service.Callback(context.Background(), "google", "code-1", state)
	if err != nil {
		t.Fatalf("Callback() error = %v", err)
	}
	if !result.PendingMerge() || result.MergeToken == "" || result.MergeEmail != existingEmail {
		t.Fatalf("result = %+v, want pending merge", result)
	}
	if result.SessionToken != "" || sessionStore.createdUserID != uuid.Nil {
		t.Error("pending merge must not issue a session")
	}
	if oidcStore.createCalls != 0 {
		t.Errorf("create calls = %d, want 0", oidcStore.createCalls)
	}
	if _, linked := oidcStore.identities[identityKey("google", "new-sub")]; linked {
		t.Error("pending merge must not attach the identity before confirmation")
	}
	if len(oidcStore.mergeTokens) != 1 {
		t.Fatalf("merge tokens = %d, want 1", len(oidcStore.mergeTokens))
	}
	record := oidcStore.mergeTokens[0]
	if record.provider != "google" || record.subject != "new-sub" || record.targetUserID != existingID {
		t.Errorf("merge token record = %+v", record)
	}
	if string(record.tokenHash) == result.MergeToken {
		t.Error("merge token was stored in plaintext")
	}
	if string(record.tokenHash) != string(HashToken(result.MergeToken)) || len(record.tokenHash) != 32 {
		t.Error("merge token hash mismatch")
	}
	if record.expiresAt.Sub(record.createdAt) != MergeTokenTTL {
		t.Errorf("merge TTL = %v, want %v", record.expiresAt.Sub(record.createdAt), MergeTokenTTL)
	}
}

func TestOIDCCallbackRejectsInvalidFlowAndTokens(t *testing.T) {
	ctx := context.Background()
	redirect := "http://localhost:5173/auth/callback/google"

	t.Run("missing code or state", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		for _, call := range [][2]string{{"", "state"}, {"code", ""}} {
			if _, err := service.Callback(ctx, "google", call[0], call[1]); !errors.Is(err, svcroot.ErrValidation) {
				t.Errorf("Callback(%q, %q) error = %v, want svcroot.ErrValidation", call[0], call[1], err)
			}
		}
	})

	t.Run("unknown state", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		if _, err := service.Callback(ctx, "google", "code-1", "not-a-state"); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("Callback(unknown state) error = %v, want svcroot.ErrValidation", err)
		}
	})

	t.Run("replayed state", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		_, state, nonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, redirect)
		if _, err := service.Callback(ctx, "google", "code-1", state); err != nil {
			t.Fatalf("first Callback() error = %v", err)
		}
		if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("replayed Callback() error = %v, want svcroot.ErrValidation", err)
		}
	})

	t.Run("expired state", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		current := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
		service.now = func() time.Time { return current }
		_, state, nonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, redirect)
		current = current.Add(OIDCStateTTL + time.Second)
		if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("expired Callback() error = %v, want svcroot.ErrValidation", err)
		}
	})

	badClaims := []struct {
		name   string
		mutate func(claims map[string]any)
	}{
		{name: "unverified email", mutate: func(claims map[string]any) { claims["email_verified"] = false }},
		{name: "missing email", mutate: func(claims map[string]any) { claims["email"] = "" }},
		{name: "nonce mismatch", mutate: func(claims map[string]any) { claims["nonce"] = "wrong-nonce" }},
		{name: "expired token", mutate: func(claims map[string]any) {
			claims["exp"] = time.Now().Add(-time.Hour).Unix()
		}},
		{name: "wrong audience", mutate: func(claims map[string]any) { claims["aud"] = "other-client" }},
		{name: "wrong issuer", mutate: func(claims map[string]any) { claims["iss"] = "https://wrong.example.com" }},
	}
	for _, tc := range badClaims {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMockOIDCProvider(t)
			oidcStore := newFakeOIDCStore()
			service, _ := newOIDCTestService(t, mock, oidcStore)
			_, state, nonce := startAndSetChallenge(t, mock, service, "google")
			claims := baseClaims(mock, "sub-1", "ana@example.com", nonce)
			tc.mutate(claims)
			mock.setTokenBehavior(claims, mock.expectedChallenge, redirect)
			if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
				t.Errorf("Callback() error = %v, want svcroot.ErrValidation", err)
			}
			if oidcStore.createCalls != 0 {
				t.Errorf("create calls = %d, want 0", oidcStore.createCalls)
			}
		})
	}

	t.Run("malformed id token", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		_, state, nonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, redirect)
		mock.mu.Lock()
		mock.idTokenOverride = "not-a-jwt"
		mock.mu.Unlock()
		if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("Callback() error = %v, want svcroot.ErrValidation", err)
		}
	})

	t.Run("wrong signing key", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		_, state, nonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, redirect)
		wrongKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("generate wrong key: %v", err)
		}
		mock.mu.Lock()
		mock.idTokenOverride = mock.signIDTokenWithKey(t, wrongKey, baseClaims(mock, "sub-1", "ana@example.com", nonce))
		mock.mu.Unlock()
		if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("Callback(wrong key) error = %v, want svcroot.ErrValidation", err)
		}
	})

	t.Run("tampered id token", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		_, state, nonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, redirect)
		token := mock.signIDToken(t, baseClaims(mock, "sub-1", "ana@example.com", nonce))
		tampered := token[:len(token)-2]
		if token[len(token)-2] == 'A' {
			tampered += "B" + token[len(token)-1:]
		} else {
			tampered += "A" + token[len(token)-1:]
		}
		mock.mu.Lock()
		mock.idTokenOverride = tampered
		mock.mu.Unlock()
		if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("Callback(tampered) error = %v, want svcroot.ErrValidation", err)
		}
	})

	t.Run("cross-provider state mismatch", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		googleProvider, err := NewOIDCProvider(ctx, mock.namedProviderConfig("google", "client-1", "secret-1", "http://localhost:5173/auth/callback/google", false))
		if err != nil {
			t.Fatalf("Google provider error = %v", err)
		}
		slackProvider, err := NewOIDCProvider(ctx, mock.namedProviderConfig("slack", "client-1", "secret-1", "http://localhost:5173/auth/callback/slack", true))
		if err != nil {
			t.Fatalf("Slack provider error = %v", err)
		}
		service := NewOIDCService(newFakeOIDCStore(), NewService(&fakeAccountsStore{}, &fakePlacementService{}, policy.NewPolicyService(), 720*time.Hour, time.Hour), map[string]OIDCProviderClient{
			"google": googleProvider,
			"slack":  slackProvider,
		}, NewMemoryOIDCStateStore())
		_, state, err := service.Start(ctx, "google")
		if err != nil {
			t.Fatalf("Start() error = %v", err)
		}
		if _, err := service.Callback(ctx, "slack", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("Callback(cross-provider) error = %v, want svcroot.ErrValidation", err)
		}
	})

	t.Run("token endpoint failure", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		_, state, nonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, redirect)
		mock.mu.Lock()
		mock.tokenStatus = http.StatusBadRequest
		mock.mu.Unlock()
		if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("Callback() error = %v, want svcroot.ErrValidation", err)
		}
	})

	t.Run("token endpoint unavailable", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		service, _ := newOIDCTestService(t, mock, newFakeOIDCStore())
		_, state, nonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "sub-1", "ana@example.com", nonce), mock.expectedChallenge, redirect)
		mock.mu.Lock()
		mock.tokenStatus = http.StatusInternalServerError
		mock.mu.Unlock()
		if _, err := service.Callback(ctx, "google", "code-1", state); !errors.Is(err, svcroot.ErrUnavailable) {
			t.Errorf("Callback() error = %v, want svcroot.ErrUnavailable", err)
		}
	})
}

func TestMemoryOIDCStateStoreOneTimeAndExpiry(t *testing.T) {
	store := NewMemoryOIDCStateStore()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	state := "state-1"
	store.Put(state, OIDCLoginState{Provider: "google", CodeVerifier: "verifier", Nonce: "nonce", ExpiresAt: now.Add(time.Minute)})
	got, ok := store.Consume(state, now)
	if !ok || got.Provider != "google" || got.CodeVerifier != "verifier" || got.Nonce != "nonce" {
		t.Fatalf("first Consume() = %+v, %v", got, ok)
	}
	if _, ok := store.Consume(state, now); ok {
		t.Error("state was consumable more than once")
	}

	expired := "expired-state"
	store.Put(expired, OIDCLoginState{Provider: "google", ExpiresAt: now.Add(-time.Second)})
	if _, ok := store.Consume(expired, now); ok {
		t.Error("expired state was accepted")
	}
}

func TestMemoryOIDCStateStoreIsBounded(t *testing.T) {
	store := NewMemoryOIDCStateStore()
	store.maxEntries = 2
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	for _, state := range []string{"a", "b", "c"} {
		store.Put(state, OIDCLoginState{Provider: "google", ExpiresAt: now.Add(time.Minute)})
	}
	if len(store.entries) != 2 || store.order.Len() != 2 {
		t.Fatalf("store size = %d entries / %d order, want 2/2", len(store.entries), store.order.Len())
	}
	if _, ok := store.Consume("a", now); ok {
		t.Error("oldest state was not evicted at capacity")
	}
	if _, ok := store.Consume("b", now); !ok {
		t.Error("state b missing after eviction")
	}
	if _, ok := store.Consume("c", now); !ok {
		t.Error("state c missing after eviction")
	}

	// Expired front entries are evicted on insertion.
	store.Put("d", OIDCLoginState{Provider: "google", ExpiresAt: now.Add(-time.Minute)})
	store.Put("e", OIDCLoginState{Provider: "google", ExpiresAt: now.Add(time.Minute)})
	if _, ok := store.Consume("e", now); !ok {
		t.Error("state e missing after expired cleanup")
	}
}

func slackIDTokenClaims(mock *mockOIDCProvider, subject, nonce string) map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":   mock.server.URL,
		"aud":   "client-1",
		"sub":   subject,
		"nonce": nonce,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}
}

func TestProviderConfigsUseIdentityScopes(t *testing.T) {
	google := GoogleOIDCProviderConfig("https://accounts.google.com", "gid", "gsecret", "https://app.example.com/auth/callback/google")
	slack := SlackOIDCProviderConfig("https://slack.com", "sid", "ssecret", "https://app.example.com/auth/callback/slack")

	if google.Name != "google" || google.UseUserInfo {
		t.Errorf("Google config = %+v", google)
	}
	if slack.Name != "slack" || !slack.UseUserInfo {
		t.Errorf("Slack config = %+v", slack)
	}
	for name, cfg := range map[string]OIDCProviderConfig{"google": google, "slack": slack} {
		seen := make(map[string]bool)
		for _, scope := range cfg.Scopes {
			seen[scope] = true
		}
		if len(cfg.Scopes) != 3 || !seen["openid"] || !seen["email"] || !seen["profile"] {
			t.Errorf("%s scopes = %v, want openid email profile only", name, cfg.Scopes)
		}
	}
}

func TestOIDCSlackUsesIdentityScopesAndUserInfo(t *testing.T) {
	mock := newMockOIDCProvider(t)
	oidcStore := newFakeOIDCStore()
	service, sessionStore := newSlackOIDCTestService(t, mock, oidcStore)

	parsed, state, nonce := startAndSetChallenge(t, mock, service, "slack")
	query := parsed.Query()
	scopes := strings.Fields(query.Get("scope"))
	if len(scopes) != 3 {
		t.Fatalf("Slack scopes = %q, want exactly three identity scopes", query.Get("scope"))
	}
	seen := make(map[string]bool)
	for _, scope := range scopes {
		seen[scope] = true
	}
	for _, required := range []string{"openid", "email", "profile"} {
		if !seen[required] {
			t.Errorf("Slack scopes %q missing %q", query.Get("scope"), required)
		}
	}
	for scope := range seen {
		switch scope {
		case "openid", "email", "profile":
		default:
			t.Errorf("unexpected Slack scope %q", scope)
		}
	}
	if query.Get("redirect_uri") != "http://localhost:5173/auth/callback/slack" {
		t.Errorf("Slack redirect_uri = %q", query.Get("redirect_uri"))
	}

	mock.setTokenBehavior(slackIDTokenClaims(mock, "slack-sub", nonce), query.Get("code_challenge"), "http://localhost:5173/auth/callback/slack")
	mock.setUserInfo(map[string]any{
		"sub":            "slack-sub",
		"email":          "Slack@Example.com",
		"email_verified": true,
		"name":           "Slack Ana",
		"picture":        "https://example.com/slack.png",
	})
	result, err := service.Callback(context.Background(), "slack", "code-1", state)
	if err != nil {
		t.Fatalf("Slack Callback() error = %v", err)
	}
	if result.PendingMerge() || result.SessionToken == "" {
		t.Fatalf("Slack result = %+v, want session", result)
	}
	if mock.userInfoRequestCount() != 1 {
		t.Errorf("userinfo requests = %d, want 1", mock.userInfoRequestCount())
	}
	if len(oidcStore.users) != 1 {
		t.Fatalf("users = %d, want 1", len(oidcStore.users))
	}
	created := oidcStore.users[sessionStore.createdUserID]
	if created.Name != "Slack Ana" || created.Email == nil || *created.Email != "slack@example.com" {
		t.Errorf("created Slack user = %+v", created)
	}
	if created.Avatar == nil || *created.Avatar != "https://example.com/slack.png" {
		t.Errorf("created Slack avatar = %v", created.Avatar)
	}
	if oidcStore.identities[identityKey("slack", "slack-sub")] != created.ID {
		t.Error("Slack identity was not linked to the created user")
	}
}

func TestOIDCSlackRejectsUserInfoProblems(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(userInfo map[string]any)
	}{
		{name: "unverified email", mutate: func(userInfo map[string]any) { userInfo["email_verified"] = false }},
		{name: "subject mismatch", mutate: func(userInfo map[string]any) { userInfo["sub"] = "other-subject" }},
		{name: "missing email", mutate: func(userInfo map[string]any) { userInfo["email"] = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := newMockOIDCProvider(t)
			oidcStore := newFakeOIDCStore()
			service, _ := newSlackOIDCTestService(t, mock, oidcStore)
			parsed, state, nonce := startAndSetChallenge(t, mock, service, "slack")
			mock.setTokenBehavior(slackIDTokenClaims(mock, "slack-sub", nonce), parsed.Query().Get("code_challenge"), "http://localhost:5173/auth/callback/slack")
			userInfo := map[string]any{
				"sub":            "slack-sub",
				"email":          "slack@example.com",
				"email_verified": true,
				"name":           "Slack Ana",
			}
			tt.mutate(userInfo)
			mock.setUserInfo(userInfo)

			if _, err := service.Callback(context.Background(), "slack", "code-1", state); !errors.Is(err, svcroot.ErrValidation) {
				t.Errorf("Callback() error = %v, want svcroot.ErrValidation", err)
			}
			if oidcStore.createCalls != 0 {
				t.Errorf("create calls = %d, want 0", oidcStore.createCalls)
			}
		})
	}
}

func TestOIDCSlackExistingIdentityAndCrossProviderMerge(t *testing.T) {
	t.Run("existing Slack identity is reused without duplicate attachment", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		oidcStore := newFakeOIDCStore()
		existingID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
		existingEmail := "slack@example.com"
		oidcStore.addUser(User{ID: existingID, Name: "Slack Ana", Email: &existingEmail})
		oidcStore.identities[identityKey("slack", "slack-sub")] = existingID
		service, sessionStore := newSlackOIDCTestService(t, mock, oidcStore)

		parsed, state, nonce := startAndSetChallenge(t, mock, service, "slack")
		mock.setTokenBehavior(slackIDTokenClaims(mock, "slack-sub", nonce), parsed.Query().Get("code_challenge"), "http://localhost:5173/auth/callback/slack")
		mock.setUserInfo(map[string]any{"sub": "slack-sub", "email": "slack@example.com", "email_verified": true, "name": "Slack Ana"})
		result, err := service.Callback(context.Background(), "slack", "code-1", state)
		if err != nil {
			t.Fatalf("Callback() error = %v", err)
		}
		if result.SessionToken == "" || result.PendingMerge() {
			t.Fatalf("result = %+v, want session", result)
		}
		if oidcStore.createCalls != 0 || len(oidcStore.identities) != 1 {
			t.Errorf("duplicate identity created: create calls %d identities %d", oidcStore.createCalls, len(oidcStore.identities))
		}
		if sessionStore.createdUserID != existingID {
			t.Errorf("session user = %v, want %v", sessionStore.createdUserID, existingID)
		}
	})

	t.Run("same verified email across Google and Slack starts merge", func(t *testing.T) {
		mock := newMockOIDCProvider(t)
		googleProvider, err := NewOIDCProvider(context.Background(), mock.namedProviderConfig("google", "client-1", "secret-1", "http://localhost:5173/auth/callback/google", false))
		if err != nil {
			t.Fatalf("Google provider error = %v", err)
		}
		slackProvider, err := NewOIDCProvider(context.Background(), mock.namedProviderConfig("slack", "client-1", "secret-1", "http://localhost:5173/auth/callback/slack", true))
		if err != nil {
			t.Fatalf("Slack provider error = %v", err)
		}
		sessionStore := &fakeAccountsStore{}
		sessions := NewService(sessionStore, &fakePlacementService{}, policy.NewPolicyService(), 720*time.Hour, time.Hour)
		oidcStore := newFakeOIDCStore()
		service := NewOIDCService(oidcStore, sessions, map[string]OIDCProviderClient{
			"google": googleProvider,
			"slack":  slackProvider,
		}, NewMemoryOIDCStateStore())

		googleURL, googleState, googleNonce := startAndSetChallenge(t, mock, service, "google")
		mock.setTokenBehavior(baseClaims(mock, "google-sub", "ana@example.com", googleNonce), googleURL.Query().Get("code_challenge"), "http://localhost:5173/auth/callback/google")
		if _, err := service.Callback(context.Background(), "google", "code-1", googleState); err != nil {
			t.Fatalf("Google Callback() error = %v", err)
		}
		googleUserID := sessionStore.createdUserID
		if len(oidcStore.users) != 1 {
			t.Fatalf("users after Google = %d, want 1", len(oidcStore.users))
		}

		slackURL, slackState, slackNonce := startAndSetChallenge(t, mock, service, "slack")
		mock.setTokenBehavior(slackIDTokenClaims(mock, "slack-sub", slackNonce), slackURL.Query().Get("code_challenge"), "http://localhost:5173/auth/callback/slack")
		mock.setUserInfo(map[string]any{"sub": "slack-sub", "email": "Ana@Example.com", "email_verified": true, "name": "Ana"})
		result, err := service.Callback(context.Background(), "slack", "code-1", slackState)
		if err != nil {
			t.Fatalf("Slack Callback() error = %v", err)
		}
		if !result.PendingMerge() || result.MergeEmail != "ana@example.com" {
			t.Fatalf("Slack result = %+v, want pending merge", result)
		}
		if len(oidcStore.users) != 1 || oidcStore.createCalls != 1 {
			t.Errorf("Slack duplicate account created: users=%d createCalls=%d", len(oidcStore.users), oidcStore.createCalls)
		}
		if _, linked := oidcStore.identities[identityKey("slack", "slack-sub")]; linked {
			t.Error("Slack identity attached before merge confirmation")
		}
		if len(oidcStore.mergeTokens) != 1 || oidcStore.mergeTokens[0].targetUserID != googleUserID || oidcStore.mergeTokens[0].provider != "slack" {
			t.Errorf("merge tokens = %+v", oidcStore.mergeTokens)
		}
	})
}

func TestParseSessionTokenShape(t *testing.T) {
	raw := base64.RawURLEncoding.EncodeToString(make([]byte, SessionTokenBytes))
	if _, err := parseSessionToken(raw); err != nil {
		t.Errorf("parseSessionToken(valid) error = %v", err)
	}
	if _, err := parseSessionToken(""); !errors.Is(err, svcroot.ErrUnauthenticated) {
		t.Errorf("parseSessionToken(empty) error = %v, want svcroot.ErrUnauthenticated", err)
	}
	if _, err := parseSessionToken(fmt.Sprintf("%s!", raw)); !errors.Is(err, svcroot.ErrUnauthenticated) {
		t.Errorf("parseSessionToken(invalid) error = %v, want svcroot.ErrUnauthenticated", err)
	}
}

func TestParseMergeTokenShape(t *testing.T) {
	raw := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{5}, SessionTokenBytes))
	hash, err := parseMergeToken(raw)
	if err != nil {
		t.Fatalf("parseMergeToken(valid) error = %v", err)
	}
	if !bytes.Equal(hash, HashToken(raw)) || len(hash) != 32 {
		t.Errorf("parseMergeToken(valid) hash = %x, want SHA-256 hash", hash)
	}
	tokens := []string{
		"",
		"not base64!",
		fmt.Sprintf("%s!", raw),
		base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		base64.RawURLEncoding.EncodeToString(make([]byte, 33)),
	}
	for _, token := range tokens {
		if _, err := parseMergeToken(token); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("parseMergeToken(%q) error = %v, want svcroot.ErrValidation", token, err)
		}
	}
}

type mergeTestEnv struct {
	service      *OIDCService
	oidcStore    *fakeOIDCStore
	sessionStore *fakeAccountsStore
	now          time.Time
}

// fakeOIDCProviderClient proves OIDC sign-in depends on the consumer contract,
// not on the concrete provider implementation or an HTTP server.
type fakeOIDCProviderClient struct {
	name          string
	usesUserInfo  bool
	token         OIDCToken
	identity      OIDCIdentity
	userInfo      OIDCProfileClaims
	userInfoCalls int
}

func (f *fakeOIDCProviderClient) Name() string       { return f.name }
func (f *fakeOIDCProviderClient) UsesUserInfo() bool { return f.usesUserInfo }
func (f *fakeOIDCProviderClient) AuthURL(state, nonce, codeVerifier string) string {
	return "https://provider.example/auth?state=" + state
}
func (f *fakeOIDCProviderClient) Exchange(context.Context, string, string) (OIDCToken, error) {
	return f.token, nil
}
func (f *fakeOIDCProviderClient) VerifyIDToken(context.Context, string) (OIDCIdentity, error) {
	return f.identity, nil
}
func (f *fakeOIDCProviderClient) UserInfo(context.Context, OIDCToken, string) (OIDCProfileClaims, error) {
	f.userInfoCalls++
	return f.userInfo, nil
}

// distinctOIDCTokenBytes returns three different 32-byte blocks so the state,
// nonce, and PKCE verifier generated by Start are distinguishable.
func distinctOIDCTokenBytes() []byte {
	seed := make([]byte, 0, SessionTokenBytes*3)
	for i := byte(1); i <= 3; i++ {
		seed = append(seed, bytes.Repeat([]byte{i}, SessionTokenBytes)...)
	}
	return seed
}

func TestOIDCCallbackWithConsumerProviderContract(t *testing.T) {
	// Start draws state, nonce, and codeVerifier in that order, so the second
	// block is the nonce that the verified identity must repeat.
	nonce, err := generateRawToken(bytes.NewReader(bytes.Repeat([]byte{2}, SessionTokenBytes)))
	if err != nil {
		t.Fatalf("generate nonce: %v", err)
	}
	verifiedClaims := OIDCProfileClaims{
		Email:         "ana@example.com",
		EmailVerified: true,
		Name:          "Ana",
	}

	tests := []struct {
		name              string
		usesUserInfo      bool
		identityClaims    OIDCProfileClaims
		userInfo          OIDCProfileClaims
		wantUserInfoCalls int
	}{
		{
			name:              "id token claims",
			identityClaims:    verifiedClaims,
			wantUserInfoCalls: 0,
		},
		{
			name:              "userinfo claims",
			usesUserInfo:      true,
			userInfo:          verifiedClaims,
			wantUserInfoCalls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &fakeOIDCProviderClient{
				name:         "google",
				usesUserInfo: tt.usesUserInfo,
				token:        OIDCToken{IDToken: "raw-id-token"},
				identity: OIDCIdentity{
					Subject: "subject-1",
					Nonce:   nonce,
					Claims:  tt.identityClaims,
				},
				userInfo: tt.userInfo,
			}
			oidcStore := newFakeOIDCStore()
			sessionStore := &fakeAccountsStore{}
			sessions := NewService(sessionStore, &fakePlacementService{}, policy.NewPolicyService(), 720*time.Hour, time.Hour)
			service := NewOIDCService(oidcStore, sessions, map[string]OIDCProviderClient{"google": provider}, NewMemoryOIDCStateStore())
			service.random = bytes.NewReader(distinctOIDCTokenBytes())

			_, state, err := service.Start(context.Background(), "google")
			if err != nil {
				t.Fatalf("Start() error = %v", err)
			}
			result, err := service.Callback(context.Background(), "google", "code-1", state)
			if err != nil {
				t.Fatalf("Callback() error = %v", err)
			}
			if result.SessionToken == "" || sessionStore.createdUserID == uuid.Nil {
				t.Errorf("Callback() result = %+v, session user = %v", result, sessionStore.createdUserID)
			}
			if oidcStore.createCalls != 1 {
				t.Errorf("CreateUserWithIdentity calls = %d, want 1", oidcStore.createCalls)
			}
			if provider.userInfoCalls != tt.wantUserInfoCalls {
				t.Errorf("UserInfo calls = %d, want %d", provider.userInfoCalls, tt.wantUserInfoCalls)
			}
		})
	}
}

func newMergeTestEnv(t *testing.T) *mergeTestEnv {
	t.Helper()
	oidcStore := newFakeOIDCStore()
	sessionStore := &fakeAccountsStore{}
	sessions := NewService(sessionStore, &fakePlacementService{}, policy.NewPolicyService(), 720*time.Hour, time.Hour)
	env := &mergeTestEnv{
		service:      NewOIDCService(oidcStore, sessions, nil, NewMemoryOIDCStateStore()),
		oidcStore:    oidcStore,
		sessionStore: sessionStore,
		now:          time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC),
	}
	env.service.now = func() time.Time { return env.now }
	sessions.now = func() time.Time { return env.now }
	return env
}

func (e *mergeTestEnv) addUser(id uuid.UUID, name string) {
	e.oidcStore.addUser(User{ID: id, Name: name})
}

func TestConfirmMergeConsumesTokenLinksIdentityAndIssuesSession(t *testing.T) {
	ctx := context.Background()
	env := newMergeTestEnv(t)
	targetID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	env.addUser(targetID, "Ana")

	pending, err := env.service.pendingMerge(ctx, "slack", "slack-sub", targetID, "ana@example.com")
	if err != nil {
		t.Fatalf("pendingMerge() error = %v", err)
	}
	if pending.SessionToken != "" || pending.MergeToken == "" || pending.MergeEmail != "ana@example.com" {
		t.Fatalf("pendingMerge() = %+v", pending)
	}
	if len(env.oidcStore.mergeTokens) != 1 {
		t.Fatalf("stored merge tokens = %d, want 1", len(env.oidcStore.mergeTokens))
	}
	record := env.oidcStore.mergeTokens[0]
	if !bytes.Equal(record.tokenHash, HashToken(pending.MergeToken)) {
		t.Error("stored merge token hash is not the SHA-256 hash of the raw token")
	}
	if bytes.Equal(record.tokenHash, []byte(pending.MergeToken)) {
		t.Error("raw merge token was stored directly")
	}
	if record.provider != "slack" || record.subject != "slack-sub" || record.targetUserID != targetID {
		t.Errorf("stored merge binding = %q %q %v", record.provider, record.subject, record.targetUserID)
	}
	if !record.createdAt.Equal(env.now) || !record.expiresAt.Equal(env.now.Add(MergeTokenTTL)) {
		t.Errorf("stored merge times = created %v expires %v", record.createdAt, record.expiresAt)
	}
	if len(env.oidcStore.identities) != 0 {
		t.Fatalf("identities linked before confirmation = %v", env.oidcStore.identities)
	}

	result, err := env.service.ConfirmMerge(ctx, pending.MergeToken)
	if err != nil {
		t.Fatalf("ConfirmMerge() error = %v", err)
	}
	if result.PendingMerge() || result.SessionToken == "" {
		t.Fatalf("ConfirmMerge() result = %+v, want session", result)
	}
	if !result.SessionExpiresAt.Equal(env.now.Add(720 * time.Hour)) {
		t.Errorf("session expiry = %v, want %v", result.SessionExpiresAt, env.now.Add(720*time.Hour))
	}
	if env.oidcStore.confirmCalls != 1 {
		t.Errorf("store ConfirmMerge calls = %d, want 1", env.oidcStore.confirmCalls)
	}
	if linked := env.oidcStore.identities[identityKey("slack", "slack-sub")]; linked != targetID {
		t.Errorf("linked identity user = %v, want %v", linked, targetID)
	}
	if len(env.oidcStore.mergeTokens) != 0 {
		t.Errorf("consumed token remains: %+v", env.oidcStore.mergeTokens)
	}
	if env.oidcStore.sessionCalls != 1 || env.oidcStore.sessionUserID != targetID {
		t.Errorf("session creation = calls %d user %v, want 1 for %v", env.oidcStore.sessionCalls, env.oidcStore.sessionUserID, targetID)
	}
	if !bytes.Equal(env.oidcStore.sessionID, HashToken(result.SessionToken)) {
		t.Error("issued session ID is not the hash of the returned session token")
	}
	if !env.oidcStore.sessionCreatedAt.Equal(env.now) || !env.oidcStore.sessionExpiresAt.Equal(result.SessionExpiresAt) {
		t.Errorf("stored session times = created %v expires %v, want %v / %v", env.oidcStore.sessionCreatedAt, env.oidcStore.sessionExpiresAt, env.now, result.SessionExpiresAt)
	}
	if env.sessionStore.createCalls != 0 {
		t.Errorf("ConfirmMerge created %d sessions outside the merge transaction, want 0", env.sessionStore.createCalls)
	}

	// Replaying the consumed token must not create another identity or session.
	if _, err := env.service.ConfirmMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrValidation) {
		t.Fatalf("replayed ConfirmMerge() error = %v, want svcroot.ErrValidation", err)
	}
	if env.oidcStore.sessionCalls != 1 {
		t.Errorf("session creations after replay = %d, want 1", env.oidcStore.sessionCalls)
	}
	if len(env.oidcStore.identities) != 1 {
		t.Errorf("identities after replay = %d, want 1", len(env.oidcStore.identities))
	}
	if err := env.service.DeclineMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrValidation) {
		t.Errorf("DeclineMerge(consumed token) error = %v, want svcroot.ErrValidation", err)
	}
}

func TestDeclineMergeDiscardsTokenWithoutTouchingAccount(t *testing.T) {
	ctx := context.Background()
	env := newMergeTestEnv(t)
	targetID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	env.addUser(targetID, "Ana")

	pending, err := env.service.pendingMerge(ctx, "google", "google-new", targetID, "ana@example.com")
	if err != nil {
		t.Fatalf("pendingMerge() error = %v", err)
	}
	if err := env.service.DeclineMerge(ctx, pending.MergeToken); err != nil {
		t.Fatalf("DeclineMerge() error = %v", err)
	}
	if env.oidcStore.declineCalls != 1 {
		t.Errorf("store DeclineMerge calls = %d, want 1", env.oidcStore.declineCalls)
	}
	if len(env.oidcStore.mergeTokens) != 0 {
		t.Errorf("declined token remains: %+v", env.oidcStore.mergeTokens)
	}
	if len(env.oidcStore.identities) != 0 {
		t.Errorf("declined merge linked an identity: %+v", env.oidcStore.identities)
	}
	if env.oidcStore.sessionCalls != 0 {
		t.Errorf("declined merge created %d sessions, want 0", env.oidcStore.sessionCalls)
	}
	if len(env.oidcStore.users) != 1 {
		t.Errorf("declined merge changed users: %d, want 1", len(env.oidcStore.users))
	}

	if err := env.service.DeclineMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrValidation) {
		t.Errorf("replayed DeclineMerge() error = %v, want svcroot.ErrValidation", err)
	}
	if _, err := env.service.ConfirmMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrValidation) {
		t.Errorf("ConfirmMerge(declined token) error = %v, want svcroot.ErrValidation", err)
	}
	if env.oidcStore.sessionCalls != 0 || len(env.oidcStore.identities) != 0 {
		t.Errorf("declined token created session/identity: sessions=%d identities=%d", env.oidcStore.sessionCalls, len(env.oidcStore.identities))
	}
}

func TestMergeEndpointsRejectInvalidExpiredAndConflictingTokens(t *testing.T) {
	ctx := context.Background()
	targetID := uuid.MustParse("01900000-0000-7000-8000-000000000001")

	t.Run("invalid token shape does not call store", func(t *testing.T) {
		env := newMergeTestEnv(t)
		env.addUser(targetID, "Ana")
		tokens := []string{
			"",
			"not base64!",
			base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
			base64.RawURLEncoding.EncodeToString(make([]byte, 33)),
		}
		for _, token := range tokens {
			if _, err := env.service.ConfirmMerge(ctx, token); !errors.Is(err, svcroot.ErrValidation) {
				t.Errorf("ConfirmMerge(%q) error = %v, want svcroot.ErrValidation", token, err)
			}
			if err := env.service.DeclineMerge(ctx, token); !errors.Is(err, svcroot.ErrValidation) {
				t.Errorf("DeclineMerge(%q) error = %v, want svcroot.ErrValidation", token, err)
			}
		}
		if env.oidcStore.confirmCalls != 0 || env.oidcStore.declineCalls != 0 {
			t.Errorf("store calls = confirm %d decline %d, want 0/0", env.oidcStore.confirmCalls, env.oidcStore.declineCalls)
		}
		if env.oidcStore.sessionCalls != 0 || len(env.oidcStore.identities) != 0 {
			t.Error("invalid merge token created session or identity")
		}
	})

	t.Run("unknown token", func(t *testing.T) {
		env := newMergeTestEnv(t)
		raw := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, SessionTokenBytes))
		if _, err := env.service.ConfirmMerge(ctx, raw); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("ConfirmMerge(unknown) error = %v, want svcroot.ErrValidation", err)
		}
		if err := env.service.DeclineMerge(ctx, raw); !errors.Is(err, svcroot.ErrValidation) {
			t.Errorf("DeclineMerge(unknown) error = %v, want svcroot.ErrValidation", err)
		}
		if env.oidcStore.sessionCalls != 0 || len(env.oidcStore.identities) != 0 {
			t.Error("unknown merge token created session or identity")
		}
	})

	t.Run("expired confirm", func(t *testing.T) {
		env := newMergeTestEnv(t)
		env.addUser(targetID, "Ana")
		pending, err := env.service.pendingMerge(ctx, "slack", "slack-expired", targetID, "ana@example.com")
		if err != nil {
			t.Fatalf("pendingMerge() error = %v", err)
		}
		env.now = env.now.Add(MergeTokenTTL)
		if _, err := env.service.ConfirmMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrValidation) {
			t.Fatalf("ConfirmMerge(expired) error = %v, want svcroot.ErrValidation", err)
		}
		if env.oidcStore.sessionCalls != 0 || len(env.oidcStore.identities) != 0 {
			t.Error("expired merge token created session or identity")
		}
		if len(env.oidcStore.mergeTokens) != 1 {
			t.Errorf("expired token row was deleted before validation: %d remaining", len(env.oidcStore.mergeTokens))
		}
	})

	t.Run("expired decline", func(t *testing.T) {
		env := newMergeTestEnv(t)
		env.addUser(targetID, "Ana")
		pending, err := env.service.pendingMerge(ctx, "slack", "slack-expired", targetID, "ana@example.com")
		if err != nil {
			t.Fatalf("pendingMerge() error = %v", err)
		}
		env.now = env.now.Add(MergeTokenTTL)
		if err := env.service.DeclineMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrValidation) {
			t.Fatalf("DeclineMerge(expired) error = %v, want svcroot.ErrValidation", err)
		}
		if len(env.oidcStore.mergeTokens) != 1 {
			t.Errorf("expired token row was deleted: %d remaining", len(env.oidcStore.mergeTokens))
		}
	})

	t.Run("deleted target account", func(t *testing.T) {
		env := newMergeTestEnv(t)
		env.addUser(targetID, "Ana")
		pending, err := env.service.pendingMerge(ctx, "slack", "slack-deleted", targetID, "ana@example.com")
		if err != nil {
			t.Fatalf("pendingMerge() error = %v", err)
		}
		env.oidcStore.mu.Lock()
		delete(env.oidcStore.users, targetID)
		env.oidcStore.mu.Unlock()
		if _, err := env.service.ConfirmMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrValidation) {
			t.Fatalf("ConfirmMerge(deleted target) error = %v, want svcroot.ErrValidation", err)
		}
		if env.oidcStore.sessionCalls != 0 || len(env.oidcStore.identities) != 0 {
			t.Error("merge for deleted target created session or identity")
		}
	})

	t.Run("identity already linked to another account", func(t *testing.T) {
		env := newMergeTestEnv(t)
		otherID := uuid.MustParse("01900000-0000-7000-8000-000000000002")
		env.addUser(targetID, "Ana")
		env.addUser(otherID, "Other")
		env.oidcStore.mu.Lock()
		env.oidcStore.identities[identityKey("slack", "slack-conflict")] = otherID
		env.oidcStore.mu.Unlock()
		pending, err := env.service.pendingMerge(ctx, "slack", "slack-conflict", targetID, "ana@example.com")
		if err != nil {
			t.Fatalf("pendingMerge() error = %v", err)
		}
		if _, err := env.service.ConfirmMerge(ctx, pending.MergeToken); !errors.Is(err, svcroot.ErrConflict) {
			t.Fatalf("ConfirmMerge(conflict) error = %v, want svcroot.ErrConflict", err)
		}
		if env.oidcStore.sessionCalls != 0 {
			t.Errorf("conflicting merge created %d sessions, want 0", env.oidcStore.sessionCalls)
		}
		if linked := env.oidcStore.identities[identityKey("slack", "slack-conflict")]; linked != otherID {
			t.Errorf("identity owner after conflict = %v, want %v", linked, otherID)
		}
		if len(env.oidcStore.mergeTokens) != 1 {
			t.Errorf("conflicting merge changed token rows: %d remaining", len(env.oidcStore.mergeTokens))
		}
	})

	t.Run("identity already linked to target", func(t *testing.T) {
		env := newMergeTestEnv(t)
		env.addUser(targetID, "Ana")
		env.oidcStore.mu.Lock()
		env.oidcStore.identities[identityKey("slack", "slack-same")] = targetID
		env.oidcStore.mu.Unlock()
		pending, err := env.service.pendingMerge(ctx, "slack", "slack-same", targetID, "ana@example.com")
		if err != nil {
			t.Fatalf("pendingMerge() error = %v", err)
		}
		result, err := env.service.ConfirmMerge(ctx, pending.MergeToken)
		if err != nil {
			t.Fatalf("ConfirmMerge(same identity) error = %v", err)
		}
		if result.SessionToken == "" || env.oidcStore.sessionUserID != targetID {
			t.Errorf("ConfirmMerge(same identity) = %+v, session user %v", result, env.oidcStore.sessionUserID)
		}
		if len(env.oidcStore.mergeTokens) != 0 {
			t.Errorf("token remains after idempotent confirm: %d", len(env.oidcStore.mergeTokens))
		}
	})
}
