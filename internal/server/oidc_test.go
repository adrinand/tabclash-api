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

	"github.com/adrinand/tabclash-api/internal/config"
	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
)

type fakeOIDCService struct {
	startURL      string
	startState    string
	startErr      error
	startProvider string

	callbackResult   service.OIDCLoginResult
	callbackErr      error
	callbackProvider string
	callbackCode     string
	callbackState    string
	callbackCalls    int
}

func (f *fakeOIDCService) Start(_ context.Context, provider string) (string, string, error) {
	f.startProvider = provider
	if f.startErr != nil {
		return "", "", f.startErr
	}
	return f.startURL, f.startState, nil
}

func (f *fakeOIDCService) Callback(_ context.Context, provider, code, state string) (service.OIDCLoginResult, error) {
	f.callbackCalls++
	f.callbackProvider = provider
	f.callbackCode = code
	f.callbackState = state
	if f.callbackErr != nil {
		return service.OIDCLoginResult{}, f.callbackErr
	}
	return f.callbackResult, nil
}

func newOIDCTestServer(t *testing.T, oidc OIDCService) (*Server, *bytes.Buffer) {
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
	return New(cfg, logger, nil, oidc), &logs
}

func cookieByName(cookies []*http.Cookie, name string) *http.Cookie {
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

func TestOIDCStartRedirectsAndBoundsStateToBrowser(t *testing.T) {
	fake := &fakeOIDCService{startURL: "https://accounts.google.com/o/oauth2/v2/auth?state=abc", startState: "abc"}
	srv, _ := newOIDCTestServer(t, fake)

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/google/start", nil)
	srv.Handler().ServeHTTP(recorder, req)

	if recorder.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302; body=%s", recorder.Code, recorder.Body.String())
	}
	if location := recorder.Header().Get("Location"); location != fake.startURL {
		t.Errorf("Location = %q, want %q", location, fake.startURL)
	}
	if cacheControl := recorder.Header().Get("Cache-Control"); cacheControl != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cacheControl)
	}
	if fake.startProvider != "google" {
		t.Errorf("provider = %q, want google", fake.startProvider)
	}
	stateCookie := cookieByName(recorder.Result().Cookies(), oidcStateCookieName)
	if stateCookie == nil || stateCookie.Value != "abc" {
		t.Fatalf("state cookie = %+v, want value abc", stateCookie)
	}
	if stateCookie.Path != oidcStateCookiePath || !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("state cookie flags = %+v", stateCookie)
	}

	t.Run("unknown provider", func(t *testing.T) {
		fake := &fakeOIDCService{startErr: service.ErrNotFound}
		srv, _ := newOIDCTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/auth/nope/start", nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", recorder.Code)
		}
	})

	t.Run("unavailable provider", func(t *testing.T) {
		fake := &fakeOIDCService{startErr: service.ErrUnavailable}
		srv, _ := newOIDCTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/auth/google/start", nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", recorder.Code)
		}
		var envelope httpx.ErrorResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
		if envelope.Error.Code != httpx.CodeServiceUnavailable {
			t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodeServiceUnavailable)
		}
	})

	t.Run("nil oidc service", func(t *testing.T) {
		srv, _ := newOIDCTestServer(t, nil)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/auth/google/start", nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", recorder.Code)
		}
	})
}

func callbackRequest(provider, query, stateCookie string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/auth/"+provider+"/callback?"+query, nil)
	if stateCookie != "" {
		req.AddCookie(&http.Cookie{Name: oidcStateCookieName, Value: stateCookie})
	}
	return req
}

func TestOIDCCallbackIssuesSessionOrPendingMerge(t *testing.T) {
	t.Run("session", func(t *testing.T) {
		expires := time.Date(2027, 1, 17, 10, 0, 0, 0, time.UTC)
		fake := &fakeOIDCService{callbackResult: service.OIDCLoginResult{
			SessionToken:     "raw-session-token",
			SessionExpiresAt: expires,
		}}
		srv, _ := newOIDCTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, callbackRequest("google", "code=code-1&state=state-1", "state-1"))

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if cacheControl := recorder.Header().Get("Cache-Control"); cacheControl != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", cacheControl)
		}
		if fake.callbackCalls != 1 || fake.callbackProvider != "google" || fake.callbackCode != "code-1" || fake.callbackState != "state-1" {
			t.Errorf("callback args = %d %q %q %q", fake.callbackCalls, fake.callbackProvider, fake.callbackCode, fake.callbackState)
		}
		cookies := recorder.Result().Cookies()
		sessionCookie := cookieByName(cookies, sessionCookieName)
		if sessionCookie == nil || sessionCookie.Value != "raw-session-token" {
			t.Fatalf("session cookie = %+v", sessionCookie)
		}
		if !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteLaxMode || sessionCookie.Path != "/" {
			t.Errorf("session cookie flags = %+v", sessionCookie)
		}
		if !sessionCookie.Expires.Equal(expires) {
			t.Errorf("session cookie expires = %v, want %v", sessionCookie.Expires, expires)
		}
		stateCookie := cookieByName(cookies, oidcStateCookieName)
		if stateCookie == nil || stateCookie.Value != "" || stateCookie.MaxAge >= 0 {
			t.Errorf("state cookie not cleared: %+v", stateCookie)
		}
	})

	t.Run("pending merge", func(t *testing.T) {
		fake := &fakeOIDCService{callbackResult: service.OIDCLoginResult{
			MergeToken: "merge-token-1",
			MergeEmail: "ana@example.com",
		}}
		srv, _ := newOIDCTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, callbackRequest("google", "code=code-1&state=state-1", "state-1"))

		if recorder.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202; body=%s", recorder.Code, recorder.Body.String())
		}
		var body struct {
			MergeToken string `json:"merge_token"`
			Email      string `json:"email"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
		if body.MergeToken != "merge-token-1" || body.Email != "ana@example.com" {
			t.Errorf("body = %+v", body)
		}
		cookies := recorder.Result().Cookies()
		if cookieByName(cookies, sessionCookieName) != nil {
			t.Error("pending merge must not set a session cookie")
		}
		if stateCookie := cookieByName(cookies, oidcStateCookieName); stateCookie == nil || stateCookie.MaxAge >= 0 {
			t.Errorf("state cookie not cleared: %+v", stateCookie)
		}
	})
}

func TestOIDCCallbackRejectsInvalidRequests(t *testing.T) {
	tests := []struct {
		name             string
		query            string
		state            string
		fake             *fakeOIDCService
		wantStatus       int
		wantCode         string
		wantStateCleared bool
	}{
		{
			name:             "provider error",
			query:            "error=access_denied&state=state-1",
			state:            "state-1",
			fake:             &fakeOIDCService{},
			wantStatus:       http.StatusBadRequest,
			wantCode:         httpx.CodeValidationError,
			wantStateCleared: true,
		},
		{
			name:             "provider error mismatched cookie does not clear",
			query:            "error=access_denied&state=state-1",
			state:            "other-state",
			fake:             &fakeOIDCService{},
			wantStatus:       http.StatusBadRequest,
			wantCode:         httpx.CodeValidationError,
			wantStateCleared: false,
		},
		{
			name:             "missing code",
			query:            "state=state-1",
			state:            "state-1",
			fake:             &fakeOIDCService{},
			wantStatus:       http.StatusBadRequest,
			wantCode:         httpx.CodeValidationError,
			wantStateCleared: true,
		},
		{
			name:             "missing state cookie",
			query:            "code=code-1&state=state-1",
			state:            "",
			fake:             &fakeOIDCService{},
			wantStatus:       http.StatusBadRequest,
			wantCode:         httpx.CodeValidationError,
			wantStateCleared: false,
		},
		{
			name:             "state cookie mismatch",
			query:            "code=code-1&state=state-1",
			state:            "other-state",
			fake:             &fakeOIDCService{},
			wantStatus:       http.StatusBadRequest,
			wantCode:         httpx.CodeValidationError,
			wantStateCleared: false,
		},
		{
			name:             "invalid callback",
			query:            "code=code-1&state=state-1",
			state:            "state-1",
			fake:             &fakeOIDCService{callbackErr: service.ErrValidation},
			wantStatus:       http.StatusBadRequest,
			wantCode:         httpx.CodeValidationError,
			wantStateCleared: true,
		},
		{
			name:             "provider unavailable",
			query:            "code=code-1&state=state-1",
			state:            "state-1",
			fake:             &fakeOIDCService{callbackErr: service.ErrUnavailable},
			wantStatus:       http.StatusServiceUnavailable,
			wantCode:         httpx.CodeServiceUnavailable,
			wantStateCleared: true,
		},
		{
			name:             "unknown provider",
			query:            "code=code-1&state=state-1",
			state:            "state-1",
			fake:             &fakeOIDCService{callbackErr: service.ErrNotFound},
			wantStatus:       http.StatusNotFound,
			wantCode:         httpx.CodeNotFound,
			wantStateCleared: true,
		},
		{
			name:             "internal error",
			query:            "code=code-1&state=state-1",
			state:            "state-1",
			fake:             &fakeOIDCService{callbackErr: errors.New("db down")},
			wantStatus:       http.StatusInternalServerError,
			wantCode:         httpx.CodeInternalError,
			wantStateCleared: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := newOIDCTestServer(t, tt.fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, callbackRequest("google", tt.query, tt.state))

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
			stateCookie := cookieByName(recorder.Result().Cookies(), oidcStateCookieName)
			if tt.wantStateCleared {
				if stateCookie == nil || stateCookie.MaxAge >= 0 {
					t.Errorf("state cookie not cleared: %+v", stateCookie)
				}
			} else if stateCookie != nil && stateCookie.MaxAge < 0 {
				t.Errorf("state cookie was cleared on unmatched state: %+v", stateCookie)
			}
		})
	}
}

func TestOIDCCallbackNilService(t *testing.T) {
	srv, _ := newOIDCTestServer(t, nil)
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, callbackRequest("google", "code=code-1&state=state-1", "state-1"))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
	if stateCookie := cookieByName(recorder.Result().Cookies(), oidcStateCookieName); stateCookie != nil && stateCookie.MaxAge < 0 {
		t.Errorf("state cookie was cleared with unavailable service: %+v", stateCookie)
	}
}
