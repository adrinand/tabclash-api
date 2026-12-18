package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSessionCookies(t *testing.T) {
	expiresAt := time.Date(2027, 1, 17, 10, 0, 0, 0, time.UTC)
	recorder := httptest.NewRecorder()
	setSessionCookie(recorder, "raw-token", expiresAt)

	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d, want 1", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != sessionCookieName || cookie.Value != "raw-token" {
		t.Errorf("cookie = %s=%q", cookie.Name, cookie.Value)
	}
	if cookie.Path != "/" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie flags = path %q HttpOnly %v Secure %v SameSite %v", cookie.Path, cookie.HttpOnly, cookie.Secure, cookie.SameSite)
	}
	if !cookie.Expires.Equal(expiresAt) {
		t.Errorf("cookie expires = %v, want %v", cookie.Expires, expiresAt)
	}

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
	if got := sessionTokenFromRequest(request); got != "raw-token" {
		t.Errorf("sessionTokenFromRequest() = %q, want raw-token", got)
	}
	if got := sessionTokenFromRequest(httptest.NewRequest(http.MethodGet, "/", nil)); got != "" {
		t.Errorf("sessionTokenFromRequest(no cookie) = %q, want empty", got)
	}

	clearRecorder := httptest.NewRecorder()
	clearSessionCookie(clearRecorder)
	clearCookies := clearRecorder.Result().Cookies()
	if len(clearCookies) != 1 {
		t.Fatalf("clear cookies = %d, want 1", len(clearCookies))
	}
	cleared := clearCookies[0]
	if cleared.Value != "" || cleared.MaxAge >= 0 || !cleared.HttpOnly || !cleared.Secure || cleared.SameSite != http.SameSiteLaxMode {
		t.Errorf("cleared cookie = %+v", cleared)
	}
}
