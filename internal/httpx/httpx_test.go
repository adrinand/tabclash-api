package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteErrorEnvelope(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteError(recorder, http.StatusBadRequest, CodeValidationError, "Invalid input")

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}

	var envelope ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if envelope.Error.Code != CodeValidationError {
		t.Errorf("code = %q, want %q", envelope.Error.Code, CodeValidationError)
	}
	if envelope.Error.Message != "Invalid input" {
		t.Errorf("message = %q, want Invalid input", envelope.Error.Message)
	}
}

func TestWriteJSON(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteJSON(recorder, http.StatusCreated, map[string]string{"status": "ok"})

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusCreated)
	}
	if !strings.HasSuffix(recorder.Body.String(), "\n") {
		t.Errorf("body = %q, want trailing newline", recorder.Body.String())
	}
}

func TestDecodeJSONValid(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	var dst payload
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"Ana"}`))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	if apiErr := DecodeJSON(httptest.NewRecorder(), req, &dst); apiErr != nil {
		t.Fatalf("DecodeJSON() error = %v", apiErr)
	}
	if dst.Name != "Ana" {
		t.Errorf("Name = %q, want Ana", dst.Name)
	}
}

func TestDecodeJSONRejectsInvalidInput(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}

	large := `{"name":"` + strings.Repeat("a", MaxJSONBodyBytes) + `"}`

	tests := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantCode    string
	}{
		{
			name:        "wrong content type",
			contentType: "text/plain",
			body:        `{"name":"Ana"}`,
			wantStatus:  http.StatusBadRequest,
			wantCode:    CodeValidationError,
		},
		{
			name:        "missing content type",
			contentType: "",
			body:        `{"name":"Ana"}`,
			wantStatus:  http.StatusBadRequest,
			wantCode:    CodeValidationError,
		},
		{
			name:        "unknown field",
			contentType: "application/json",
			body:        `{"name":"Ana","extra":true}`,
			wantStatus:  http.StatusBadRequest,
			wantCode:    CodeValidationError,
		},
		{
			name:        "malformed json",
			contentType: "application/json",
			body:        `{"name":`,
			wantStatus:  http.StatusBadRequest,
			wantCode:    CodeValidationError,
		},
		{
			name:        "trailing value",
			contentType: "application/json",
			body:        `{"name":"Ana"}{"name":"Bob"}`,
			wantStatus:  http.StatusBadRequest,
			wantCode:    CodeValidationError,
		},
		{
			name:        "empty body",
			contentType: "application/json",
			body:        "",
			wantStatus:  http.StatusBadRequest,
			wantCode:    CodeValidationError,
		},
		{
			name:        "body too large",
			contentType: "application/json",
			body:        large,
			wantStatus:  http.StatusRequestEntityTooLarge,
			wantCode:    CodePayloadTooLarge,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dst payload
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(tt.body))
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			apiErr := DecodeJSON(httptest.NewRecorder(), req, &dst)
			if apiErr == nil {
				t.Fatal("DecodeJSON() error = nil, want error")
			}
			if apiErr.Status != tt.wantStatus {
				t.Errorf("status = %d, want %d", apiErr.Status, tt.wantStatus)
			}
			if apiErr.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", apiErr.Code, tt.wantCode)
			}
		})
	}
}

func TestRequestIDContext(t *testing.T) {
	ctx := WithRequestID(context.Background(), "abc-123")
	if got := RequestIDFromContext(ctx); got != "abc-123" {
		t.Errorf("RequestIDFromContext() = %q, want abc-123", got)
	}
	if got := RequestIDFromContext(context.Background()); got != "" {
		t.Errorf("RequestIDFromContext(background) = %q, want empty", got)
	}
}
