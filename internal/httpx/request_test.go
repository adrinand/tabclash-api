package httpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequireJSONRequest(t *testing.T) {
	tests := []struct {
		name        string
		accept      string
		contentType string
		wantNext    bool
	}{
		{name: "accept json", accept: "application/json", wantNext: true},
		{name: "accept json with params", accept: "application/json; charset=utf-8", wantNext: true},
		{name: "content type json", contentType: "application/json", wantNext: true},
		{name: "no headers", wantNext: false},
		{name: "text accept", accept: "text/html", wantNext: false},
		{name: "form content type", contentType: "application/x-www-form-urlencoded", wantNext: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nextCalled := false
			handler := RequireJSONRequest(func(w http.ResponseWriter, r *http.Request) {
				nextCalled = true
				w.WriteHeader(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			recorder := httptest.NewRecorder()
			handler(recorder, req)

			if nextCalled != tt.wantNext {
				t.Fatalf("next called = %v, want %v", nextCalled, tt.wantNext)
			}
			if tt.wantNext {
				if recorder.Code != http.StatusNoContent {
					t.Errorf("status = %d, want 204", recorder.Code)
				}
				return
			}
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400", recorder.Code)
			}
			var envelope ErrorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("response is not JSON: %v", err)
			}
			if envelope.Error.Code != CodeValidationError {
				t.Errorf("code = %q, want %q", envelope.Error.Code, CodeValidationError)
			}
		})
	}
}

func TestWriteUnauthorized(t *testing.T) {
	recorder := httptest.NewRecorder()
	WriteUnauthorized(recorder)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}
	var envelope ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if envelope.Error.Code != CodeUnauthorized || envelope.Error.Message != "No session" {
		t.Errorf("error = %+v", envelope.Error)
	}
}
