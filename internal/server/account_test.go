package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/config"
	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/auth"
	"github.com/adrinand/tabclash-api/internal/service/placement"
)

type fakeAccounts struct {
	state            auth.AuthState
	authErr          error
	lastRawToken     string
	me               auth.Me
	meErr            error
	logoutSessionIDs [][]byte
	logoutErr        error
	logoutAllUserIDs []uuid.UUID
	logoutAllErr     error
	optInCalls       []struct {
		userID uuid.UUID
		optIn  bool
	}
	optInErr    error
	deleteCalls []struct {
		userID           uuid.UUID
		sessionCreatedAt time.Time
	}
	deleteErr error
}

func (f *fakeAccounts) Authenticate(_ context.Context, rawToken string) (auth.AuthState, error) {
	f.lastRawToken = rawToken
	if f.authErr != nil {
		return auth.AuthState{}, f.authErr
	}
	return f.state, nil
}

func (f *fakeAccounts) Logout(_ context.Context, sessionID []byte) error {
	f.logoutSessionIDs = append(f.logoutSessionIDs, append([]byte(nil), sessionID...))
	return f.logoutErr
}

func (f *fakeAccounts) LogoutAll(_ context.Context, userID uuid.UUID) error {
	f.logoutAllUserIDs = append(f.logoutAllUserIDs, userID)
	return f.logoutAllErr
}

func (f *fakeAccounts) Me(_ context.Context, _ uuid.UUID) (auth.Me, error) {
	if f.meErr != nil {
		return auth.Me{}, f.meErr
	}
	return f.me, nil
}

func (f *fakeAccounts) UpdateLeaderboardOptIn(_ context.Context, userID uuid.UUID, optIn bool) (auth.Me, error) {
	f.optInCalls = append(f.optInCalls, struct {
		userID uuid.UUID
		optIn  bool
	}{userID: userID, optIn: optIn})
	if f.optInErr != nil {
		return auth.Me{}, f.optInErr
	}
	me := f.me
	me.LeaderboardOptIn = optIn
	return me, nil
}

func (f *fakeAccounts) DeleteAccount(_ context.Context, userID uuid.UUID, sessionCreatedAt time.Time) error {
	f.deleteCalls = append(f.deleteCalls, struct {
		userID           uuid.UUID
		sessionCreatedAt time.Time
	}{userID: userID, sessionCreatedAt: sessionCreatedAt})
	return f.deleteErr
}

func newAccountTestServer(t *testing.T, accounts AuthService) (*Server, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := config.Config{
		Port:                   8080,
		Env:                    "test",
		LogLevel:               slog.LevelDebug,
		RequestTimeout:         time.Second,
		ShutdownTimeout:        time.Second,
		SessionTTL:             720 * time.Hour,
		SessionRefreshInterval: time.Hour,
	}
	return New(cfg, logger, accounts, nil, nil, nil), &logs
}

func authenticatedRequest(method, path, rawToken string, body *bytes.Buffer) *http.Request {
	var req *http.Request
	if body != nil {
		req = httptest.NewRequest(method, path, body)
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: rawToken})
	req.Header.Set("Accept", "application/json")
	return req
}

func sampleAuthState() (uuid.UUID, []byte, auth.AuthState) {
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	sessionID := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	state := auth.AuthState{
		Session: auth.Session{
			ID:        sessionID,
			UserID:    userID,
			ExpiresAt: time.Date(2027, 1, 17, 10, 0, 0, 0, time.UTC),
		},
		User: auth.User{ID: userID, Name: "Ana"},
	}
	return userID, sessionID, state
}

func sampleMe() auth.Me {
	return auth.Me{
		ID:                 uuid.MustParse("01900000-0000-7000-8000-000000000001"),
		Name:               "Ana",
		Email:              stringPtr("ana@example.com"),
		Avatar:             nil,
		Identities:         []auth.Identity{{Provider: "google"}, {Provider: "slack"}},
		LeaderboardOptIn:   false,
		GeneralBoardStatus: "eligible",
		IsPlatformAdmin:    false,
		Placement: []placement.PlacementProgress{
			{Sport: "foosball", Format: "singles", Matches: 2, Opponents: 1, MatchesRequired: 10, OpponentsRequired: 5},
		},
	}
}

func stringPtr(value string) *string { return &value }

func TestProtectedRoutesRequireValidSession(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "get me", method: http.MethodGet, path: "/api/me"},
		{name: "delete me", method: http.MethodDelete, path: "/api/me"},
		{name: "put opt-in", method: http.MethodPut, path: "/api/me/leaderboard-optin"},
		{name: "logout", method: http.MethodPost, path: "/api/auth/logout"},
		{name: "logout all", method: http.MethodPost, path: "/api/auth/logout-all"},
	}
	for _, tt := range tests {
		t.Run(tt.name+" no cookie", func(t *testing.T) {
			fake := &fakeAccounts{}
			srv, _ := newAccountTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.path, nil))

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
			}
			var envelope httpx.ErrorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if envelope.Error.Code != httpx.CodeUnauthorized {
				t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodeUnauthorized)
			}
		})

		t.Run(tt.name+" rejected session", func(t *testing.T) {
			fake := &fakeAccounts{authErr: service.ErrUnauthenticated}
			srv, _ := newAccountTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, authenticatedRequest(tt.method, tt.path, "stale-token", nil))

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
			}
			var envelope httpx.ErrorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if envelope.Error.Code != httpx.CodeUnauthorized {
				t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodeUnauthorized)
			}
			cookies := recorder.Result().Cookies()
			if len(cookies) != 1 || cookies[0].MaxAge >= 0 {
				t.Errorf("expected session cookie to be cleared, got %+v", cookies)
			}
		})
	}
}

func TestGetMeReturnsCurrentUser(t *testing.T) {
	_, _, state := sampleAuthState()
	fake := &fakeAccounts{state: state, me: sampleMe()}
	srv, _ := newAccountTestServer(t, fake)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me", "raw-token", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	if fake.lastRawToken != "raw-token" {
		t.Errorf("Authenticate token = %q, want raw-token", fake.lastRawToken)
	}
	var got auth.Me
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if got.ID != state.User.ID || got.Name != "Ana" || got.Email == nil || *got.Email != "ana@example.com" {
		t.Errorf("Me = %+v", got)
	}
	if len(got.Identities) != 2 || got.Identities[0].Provider != "google" || got.Identities[1].Provider != "slack" {
		t.Errorf("Identities = %+v", got.Identities)
	}
	if len(got.Placement) != 1 || got.Placement[0].MatchesRequired != 10 || got.Placement[0].OpponentsRequired != 5 {
		t.Errorf("Placement = %+v", got.Placement)
	}
}

func TestSlidingSessionRefreshUpdatesCookie(t *testing.T) {
	_, _, state := sampleAuthState()
	state.Refreshed = true
	fake := &fakeAccounts{state: state, me: sampleMe()}
	srv, _ := newAccountTestServer(t, fake)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me", "raw-token", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d, want 1", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != sessionCookieName || cookie.Value != "raw-token" {
		t.Errorf("cookie = %s=%q", cookie.Name, cookie.Value)
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" {
		t.Errorf("cookie flags = %+v", cookie)
	}
	if !cookie.Expires.Equal(state.Session.ExpiresAt) {
		t.Errorf("cookie expires = %v, want %v", cookie.Expires, state.Session.ExpiresAt)
	}
}

func TestPutLeaderboardOptIn(t *testing.T) {
	userID, _, state := sampleAuthState()
	fake := &fakeAccounts{state: state, me: sampleMe()}
	srv, _ := newAccountTestServer(t, fake)

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantCode   string
		wantOptIn  bool
	}{
		{name: "enable", body: `{"leaderboard_opt_in":true}`, wantStatus: http.StatusOK, wantOptIn: true},
		{name: "disable", body: `{"leaderboard_opt_in":false}`, wantStatus: http.StatusOK, wantOptIn: false},
		{name: "missing field", body: `{}`, wantStatus: http.StatusBadRequest, wantCode: httpx.CodeValidationError},
		{name: "unknown field", body: `{"leaderboard_opt_in":true,"extra":1}`, wantStatus: http.StatusBadRequest, wantCode: httpx.CodeValidationError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake.optInCalls = nil
			req := authenticatedRequest(http.MethodPut, "/api/me/leaderboard-optin", "raw-token", bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, req)

			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
			if tt.wantStatus != http.StatusOK {
				var envelope httpx.ErrorResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
					t.Fatalf("response is not JSON: %v", err)
				}
				if envelope.Error.Code != tt.wantCode {
					t.Errorf("code = %q, want %q", envelope.Error.Code, tt.wantCode)
				}
				if len(fake.optInCalls) != 0 {
					t.Errorf("UpdateLeaderboardOptIn called %d times on invalid body", len(fake.optInCalls))
				}
				return
			}
			if len(fake.optInCalls) != 1 || fake.optInCalls[0].userID != userID || fake.optInCalls[0].optIn != tt.wantOptIn {
				t.Errorf("opt-in calls = %+v", fake.optInCalls)
			}
			var me auth.Me
			if err := json.Unmarshal(recorder.Body.Bytes(), &me); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if me.LeaderboardOptIn != tt.wantOptIn {
				t.Errorf("response leaderboard_opt_in = %v, want %v", me.LeaderboardOptIn, tt.wantOptIn)
			}
		})
	}
}

func TestLogoutAndLogoutAll(t *testing.T) {
	t.Run("logout", func(t *testing.T) {
		_, sessionID, state := sampleAuthState()
		fake := &fakeAccounts{state: state}
		srv, _ := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/auth/logout", "raw-token", nil))

		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", recorder.Code)
		}
		if recorder.Body.Len() != 0 {
			t.Errorf("body = %q, want empty", recorder.Body.String())
		}
		if len(fake.logoutSessionIDs) != 1 || !bytes.Equal(fake.logoutSessionIDs[0], sessionID) {
			t.Errorf("logout session IDs = %v, want %v", fake.logoutSessionIDs, sessionID)
		}
		cookies := recorder.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Value != "" || cookies[0].MaxAge >= 0 {
			t.Errorf("logout did not clear cookie: %+v", cookies)
		}
	})

	t.Run("logout all", func(t *testing.T) {
		userID, _, state := sampleAuthState()
		fake := &fakeAccounts{state: state}
		srv, _ := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/auth/logout-all", "raw-token", nil))

		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", recorder.Code)
		}
		if len(fake.logoutAllUserIDs) != 1 || fake.logoutAllUserIDs[0] != userID {
			t.Errorf("logout-all user IDs = %v, want %v", fake.logoutAllUserIDs, userID)
		}
		cookies := recorder.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Value != "" || cookies[0].MaxAge >= 0 {
			t.Errorf("logout-all did not clear cookie: %+v", cookies)
		}
	})
}

func TestLogoutRequiresJSONHeaders(t *testing.T) {
	for _, path := range []string{"/api/auth/logout", "/api/auth/logout-all"} {
		t.Run(path, func(t *testing.T) {
			_, _, state := sampleAuthState()
			fake := &fakeAccounts{state: state}
			srv, _ := newAccountTestServer(t, fake)
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, req)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%s", recorder.Code, recorder.Body.String())
			}
			if len(fake.logoutSessionIDs) != 0 || len(fake.logoutAllUserIDs) != 0 {
				t.Error("logout handler ran without JSON headers")
			}
		})
	}
}

func TestLogoutAllowsJSONContentType(t *testing.T) {
	_, _, state := sampleAuthState()
	fake := &fakeAccounts{state: state}
	srv, _ := newAccountTestServer(t, fake)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestAccountInternalErrorsReturn500(t *testing.T) {
	_, _, state := sampleAuthState()

	t.Run("auth store failure", func(t *testing.T) {
		fake := &fakeAccounts{authErr: errors.New("db down")}
		srv, logs := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me", "raw-token", nil))
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", recorder.Code)
		}
		if !bytes.Contains(logs.Bytes(), []byte("request failed")) {
			t.Errorf("logs = %s, want authentication failure log", logs.String())
		}
	})

	t.Run("me load failure", func(t *testing.T) {
		fake := &fakeAccounts{state: state, meErr: errors.New("db down")}
		srv, logs := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me", "raw-token", nil))
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", recorder.Code)
		}
		if !bytes.Contains(logs.Bytes(), []byte("request failed")) {
			t.Errorf("logs = %s, want me load failure log", logs.String())
		}
	})

	t.Run("logout failure", func(t *testing.T) {
		fake := &fakeAccounts{state: state, logoutErr: errors.New("db down")}
		srv, logs := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/auth/logout", "raw-token", nil))
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", recorder.Code)
		}
		if !bytes.Contains(logs.Bytes(), []byte("request failed")) {
			t.Errorf("logs = %s, want logout failure log", logs.String())
		}
	})

	t.Run("logout all failure", func(t *testing.T) {
		fake := &fakeAccounts{state: state, logoutAllErr: errors.New("db down")}
		srv, logs := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/auth/logout-all", "raw-token", nil))
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", recorder.Code)
		}
		if !bytes.Contains(logs.Bytes(), []byte("request failed")) {
			t.Errorf("logs = %s, want logout-all failure log", logs.String())
		}
	})

	t.Run("me deleted user", func(t *testing.T) {
		fake := &fakeAccounts{state: state, meErr: service.ErrUnauthenticated}
		srv, _ := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me", "raw-token", nil))
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", recorder.Code)
		}
		cookies := recorder.Result().Cookies()
		if len(cookies) != 1 || cookies[0].MaxAge >= 0 {
			t.Errorf("expected cleared cookie, got %+v", cookies)
		}
	})

	t.Run("opt-in deleted user", func(t *testing.T) {
		fake := &fakeAccounts{state: state, optInErr: service.ErrUnauthenticated}
		srv, _ := newAccountTestServer(t, fake)
		req := authenticatedRequest(http.MethodPut, "/api/me/leaderboard-optin", "raw-token", bytes.NewBufferString(`{"leaderboard_opt_in":true}`))
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", recorder.Code)
		}
		cookies := recorder.Result().Cookies()
		if len(cookies) != 1 || cookies[0].MaxAge >= 0 {
			t.Errorf("expected cleared cookie, got %+v", cookies)
		}
	})
}

func TestDeleteMe(t *testing.T) {
	createdAt := time.Date(2026, 12, 18, 9, 59, 0, 0, time.UTC)

	t.Run("success takes no body and clears session cookie", func(t *testing.T) {
		userID, _, state := sampleAuthState()
		state.Session.CreatedAt = createdAt
		fake := &fakeAccounts{state: state}
		srv, _ := newAccountTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodDelete, "/api/me", "raw-token", nil))

		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204; body=%s", recorder.Code, recorder.Body.String())
		}
		if recorder.Body.Len() != 0 {
			t.Errorf("body = %q, want empty", recorder.Body.String())
		}
		if cacheControl := recorder.Header().Get("Cache-Control"); cacheControl != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", cacheControl)
		}
		if len(fake.deleteCalls) != 1 {
			t.Fatalf("DeleteAccount calls = %d, want 1", len(fake.deleteCalls))
		}
		call := fake.deleteCalls[0]
		if call.userID != userID || !call.sessionCreatedAt.Equal(createdAt) {
			t.Errorf("DeleteAccount call = %+v, want user %v created %v", call, userID, createdAt)
		}
		cookie := cookieByName(recorder.Result().Cookies(), sessionCookieName)
		if cookie == nil || cookie.Value != "" || cookie.MaxAge >= 0 {
			t.Errorf("session cookie not cleared: %+v", cookie)
		}
	})

	t.Run("requires JSON mutation headers", func(t *testing.T) {
		_, _, state := sampleAuthState()
		state.Session.CreatedAt = createdAt
		fake := &fakeAccounts{state: state}
		srv, _ := newAccountTestServer(t, fake)
		req := httptest.NewRequest(http.MethodDelete, "/api/me", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, req)

		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body=%s", recorder.Code, recorder.Body.String())
		}
		var envelope httpx.ErrorResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
		if envelope.Error.Code != httpx.CodeValidationError {
			t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodeValidationError)
		}
		if len(fake.deleteCalls) != 0 {
			t.Errorf("DeleteAccount calls = %d, want 0", len(fake.deleteCalls))
		}
		if cookie := cookieByName(recorder.Result().Cookies(), sessionCookieName); cookie != nil {
			t.Errorf("rejected request touched session cookie: %+v", cookie)
		}
	})

	errorCases := []struct {
		name            string
		err             error
		wantStatus      int
		wantCode        string
		wantCookieClear bool
	}{
		{name: "stale reauthentication", err: service.ErrForbidden, wantStatus: http.StatusForbidden, wantCode: httpx.CodeForbidden},
		{name: "already deleted", err: service.ErrUnauthenticated, wantStatus: http.StatusUnauthorized, wantCode: httpx.CodeUnauthorized, wantCookieClear: true},
		{name: "internal", err: errors.New("db down"), wantStatus: http.StatusInternalServerError, wantCode: httpx.CodeInternalError},
	}
	for _, tt := range errorCases {
		t.Run(tt.name, func(t *testing.T) {
			_, _, state := sampleAuthState()
			state.Session.CreatedAt = createdAt
			fake := &fakeAccounts{state: state, deleteErr: tt.err}
			srv, logs := newAccountTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodDelete, "/api/me", "raw-token", nil))

			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
			var envelope httpx.ErrorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if envelope.Error.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", envelope.Error.Code, tt.wantCode)
			}
			if len(fake.deleteCalls) != 1 {
				t.Errorf("DeleteAccount calls = %+v, want one call", fake.deleteCalls)
			}
			cookie := cookieByName(recorder.Result().Cookies(), sessionCookieName)
			if tt.wantCookieClear {
				if cookie == nil || cookie.MaxAge >= 0 {
					t.Errorf("session cookie not cleared: %+v", cookie)
				}
			} else if cookie != nil {
				t.Errorf("failed delete touched session cookie: %+v", cookie)
			}
			if tt.wantStatus == http.StatusInternalServerError && !bytes.Contains(logs.Bytes(), []byte("request failed")) {
				t.Errorf("logs = %s, want failure log", logs.String())
			}
		})
	}
}
