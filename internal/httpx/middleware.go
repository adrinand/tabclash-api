package httpx

import (
	"mime"
	"net/http"
	"strings"
)

// RequireJSONRequest enforces JSON/custom-header mutation protection for
// empty-body POST endpoints such as logout, complementing SameSite=Lax cookies.
// It accepts requests that advertise JSON in Accept or Content-Type.
func RequireJSONRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "application/json") {
			if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
				WriteError(w, http.StatusBadRequest, CodeValidationError, "Accept must include application/json")
				return
			}
		}
		next(w, r)
	}
}
