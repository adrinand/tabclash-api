package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/config"
	"github.com/adrinand/tabclash-api/internal/httpx"
)

func newTestServer(t *testing.T, requestTimeout time.Duration) (*Server, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := config.Config{
		Port:                   8080,
		Env:                    "test",
		LogLevel:               slog.LevelDebug,
		RequestTimeout:         requestTimeout,
		ShutdownTimeout:        time.Second,
		SessionTTL:             time.Hour,
		SessionRefreshInterval: time.Minute,
	}
	return New(cfg, logger, nil, nil, nil, nil, nil, nil), &logs
}

func logLines(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if raw == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			t.Fatalf("log line is not valid JSON: %q: %v", raw, err)
		}
		lines = append(lines, entry)
	}
	return lines
}

// assertUUIDv7 checks that id is a UUIDv7 string.
func assertUUIDv7(t *testing.T, id string) {
	t.Helper()
	if _, err := uuid.Parse(id); err != nil {
		t.Fatalf("request ID %q is not a UUID: %v", id, err)
	}
	if len(id) != 36 || id[14] != '7' || !strings.ContainsRune("89ab", rune(id[19])) {
		t.Errorf("request ID %q is not a version 7 UUID", id)
	}
}

func TestHealthEndpoint(t *testing.T) {
	srv, _ := newTestServer(t, time.Second)
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if body["status"] != "ok" {
		t.Errorf("status body = %q, want ok", body["status"])
	}
	assertUUIDv7(t, recorder.Header().Get(requestIDHeader))
}

func TestRequestIDEchoesValidHeader(t *testing.T) {
	srv, _ := newTestServer(t, time.Second)
	provided := "11111111-1111-4111-8111-111111111111"
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set(requestIDHeader, provided)
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)

	if got := recorder.Header().Get(requestIDHeader); got != provided {
		t.Errorf("X-Request-ID = %q, want %q", got, provided)
	}
}

func TestRequestIDReplacesInvalidHeader(t *testing.T) {
	srv, _ := newTestServer(t, time.Second)
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set(requestIDHeader, "not-a-uuid")
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)

	got := recorder.Header().Get(requestIDHeader)
	if got == "not-a-uuid" {
		t.Fatal("invalid request ID was echoed back")
	}
	assertUUIDv7(t, got)
}

func TestNotFoundAndMethodNotAllowedEnvelopes(t *testing.T) {
	srv, _ := newTestServer(t, time.Second)

	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantCode   string
	}{
		{name: "not found", method: http.MethodGet, path: "/api/missing", wantStatus: http.StatusNotFound, wantCode: httpx.CodeNotFound},
		{name: "method not allowed", method: http.MethodPost, path: "/api/health", wantStatus: http.StatusMethodNotAllowed, wantCode: httpx.CodeMethodNotAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.path, nil))
			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", recorder.Code, tt.wantStatus)
			}
			var envelope httpx.ErrorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if envelope.Error.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", envelope.Error.Code, tt.wantCode)
			}
		})
	}
}

func TestRequestLogAndMetrics(t *testing.T) {
	srv, logs := newTestServer(t, time.Second)

	healthRecorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(healthRecorder, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	healthRequestID := healthRecorder.Header().Get(requestIDHeader)

	metricsRecorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(metricsRecorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if metricsRecorder.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want %d", metricsRecorder.Code, http.StatusOK)
	}
	metricsBody := metricsRecorder.Body.String()
	for _, fragment := range []string{
		"go_goroutines",
		"process_cpu_seconds_total",
		`http_requests_total{method="GET",route="/api/health",status="200"} 1`,
		"http_request_duration_seconds_bucket",
	} {
		if !strings.Contains(metricsBody, fragment) {
			t.Errorf("/metrics body does not contain %q", fragment)
		}
	}
	if strings.Contains(metricsBody, `route="/metrics"`) {
		t.Error("/metrics should not be recorded in request metrics")
	}

	lines := logLines(t, logs)
	if len(lines) != 1 {
		t.Fatalf("log lines = %d, want 1 (metrics request excluded): %s", len(lines), logs.String())
	}
	entry := lines[0]
	if entry["msg"] != "http request" {
		t.Errorf("msg = %v, want http request", entry["msg"])
	}
	if entry["method"] != http.MethodGet {
		t.Errorf("method = %v, want GET", entry["method"])
	}
	if entry["path"] != "/api/health" {
		t.Errorf("path = %v, want /api/health", entry["path"])
	}
	if entry["route"] != "/api/health" {
		t.Errorf("route = %v, want /api/health", entry["route"])
	}
	if entry["status"] != float64(http.StatusOK) {
		t.Errorf("status = %v, want 200", entry["status"])
	}
	if _, ok := entry["duration_ms"].(float64); !ok {
		t.Errorf("duration_ms = %v, want number", entry["duration_ms"])
	}
	if entry["request_id"] != healthRequestID {
		t.Errorf("request_id = %v, want %v", entry["request_id"], healthRequestID)
	}

	// Non-standard methods must not create unbounded metric label values.
	weirdRecorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(weirdRecorder, httptest.NewRequest("CUSTOM", "/api/health", nil))
	weirdMetrics := httptest.NewRecorder()
	srv.Handler().ServeHTTP(weirdMetrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if strings.Contains(weirdMetrics.Body.String(), `method="CUSTOM"`) {
		t.Error("raw method was used as a metric label")
	}
	if !strings.Contains(weirdMetrics.Body.String(), `http_requests_total{method="OTHER",route="unmatched",status="405"} 1`) {
		t.Errorf("custom method was not normalized to OTHER in metrics:\n%s", weirdMetrics.Body.String())
	}
}

func TestRequestLogRedactsPathParameters(t *testing.T) {
	srv, logs := newTestServer(t, time.Second)
	const token = "secret-invite-token"

	joinRecorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(joinRecorder, httptest.NewRequest(http.MethodPost, "/api/invites/"+token+"/join", nil))
	if joinRecorder.Code != http.StatusUnauthorized {
		t.Fatalf("join status = %d, want 401", joinRecorder.Code)
	}

	wrongMethodRecorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wrongMethodRecorder, httptest.NewRequest(http.MethodGet, "/api/invites/"+token+"/join", nil))
	if wrongMethodRecorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong-method status = %d, want 405", wrongMethodRecorder.Code)
	}

	if strings.Contains(logs.String(), token) {
		t.Fatalf("request logs leaked invite token: %s", logs.String())
	}
	lines := logLines(t, logs)
	if len(lines) != 2 {
		t.Fatalf("log lines = %d, want 2: %s", len(lines), logs.String())
	}
	if lines[0]["path"] != "/api/invites/{token}/join" {
		t.Errorf("join path = %v, want route template", lines[0]["path"])
	}
	if lines[0]["route"] != "/api/invites/{token}/join" {
		t.Errorf("join route = %v, want route template", lines[0]["route"])
	}
	if lines[1]["path"] != "unmatched" {
		t.Errorf("unmatched path = %v, want unmatched", lines[1]["path"])
	}
}

func TestTimeoutMiddlewareReturns503(t *testing.T) {
	srv, logs := newTestServer(t, 20*time.Millisecond)
	srv.router.HandleFunc("/slow", srv.timed(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})).Methods(http.MethodGet)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/slow", nil))

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
	var envelope httpx.ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if envelope.Error.Code != httpx.CodeTimeout {
		t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodeTimeout)
	}

	lines := logLines(t, logs)
	if len(lines) != 1 || lines[0]["status"] != float64(http.StatusServiceUnavailable) {
		t.Errorf("logs = %v, want one line with status 503", lines)
	}

	metricsRecorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(metricsRecorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(metricsRecorder.Body.String(), `http_requests_total{method="GET",route="/slow",status="503"} 1`) {
		t.Errorf("timeout request was not recorded in metrics:\n%s", metricsRecorder.Body.String())
	}
}

func TestTimeoutMiddlewareDoesNotOverrideWrittenResponse(t *testing.T) {
	srv, _ := newTestServer(t, 10*time.Millisecond)
	srv.router.HandleFunc("/writes-late", srv.timed(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "late"})
	})).Methods(http.MethodGet)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/writes-late", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if !strings.Contains(recorder.Body.String(), `"late"`) {
		t.Errorf("body = %q, want handler body preserved", recorder.Body.String())
	}
}

func TestPanicRecoveryReturns500(t *testing.T) {
	srv, logs := newTestServer(t, time.Second)
	srv.router.HandleFunc("/panic", func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}).Methods(http.MethodGet)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/panic", nil))

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
	var envelope httpx.ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if envelope.Error.Code != httpx.CodeInternalError {
		t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodeInternalError)
	}

	foundRecoveryLog := false
	foundRequestLog := false
	for _, entry := range logLines(t, logs) {
		if entry["msg"] == "panic recovered" {
			foundRecoveryLog = true
			if entry["panic"] != "boom" {
				t.Errorf("panic field = %v, want boom", entry["panic"])
			}
			if entry["request_id"] == "" || entry["request_id"] == nil {
				t.Error("panic log missing request_id")
			}
			if stack, _ := entry["stack"].(string); stack == "" {
				t.Error("panic log missing stack")
			}
		}
		if entry["msg"] == "http request" {
			foundRequestLog = true
			if entry["status"] != float64(http.StatusInternalServerError) {
				t.Errorf("request log status = %v, want 500", entry["status"])
			}
		}
	}
	if !foundRecoveryLog {
		t.Errorf("logs = %s, want panic recovered entry", logs.String())
	}
	if !foundRequestLog {
		t.Errorf("logs = %s, want request log entry for panic", logs.String())
	}
}
