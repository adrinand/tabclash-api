package server

import (
	"crypto/subtle"
	"errors"
	"net/http"

	"github.com/gorilla/mux"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/auth"
)

func (s *Server) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "Sign-in provider unavailable")
		return
	}
	provider := mux.Vars(r)["provider"]
	authURL, state, err := s.oidc.Start(r.Context(), provider)
	if err != nil {
		s.writeOIDCError(w, r, err)
		return
	}
	setOIDCStateCookie(w, state, auth.OIDCStateTTL)
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "Sign-in provider unavailable")
		return
	}
	provider := mux.Vars(r)["provider"]
	query := r.URL.Query()
	code := query.Get("code")
	state := query.Get("state")
	stateCookie := oidcStateFromRequest(r)
	stateMatches := state != "" && stateCookie != "" &&
		subtle.ConstantTimeCompare([]byte(state), []byte(stateCookie)) == 1

	if query.Get("error") != "" {
		if stateMatches {
			clearOIDCStateCookie(w)
		}
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "Sign-in was cancelled or failed")
		return
	}
	if code == "" || state == "" || !stateMatches {
		if stateMatches {
			clearOIDCStateCookie(w)
		}
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "Sign-in failed")
		return
	}
	clearOIDCStateCookie(w)

	result, err := s.oidc.Callback(r.Context(), provider, code, state)
	if err != nil {
		s.writeOIDCError(w, r, err)
		return
	}
	if result.PendingMerge() {
		httpx.WriteJSON(w, http.StatusAccepted, map[string]string{
			"merge_token": result.MergeToken,
			"email":       result.MergeEmail,
		})
		return
	}
	setSessionCookie(w, result.SessionToken, result.SessionExpiresAt)
	httpx.WriteJSON(w, http.StatusOK, map[string]string{})
}

type mergeRequest struct {
	MergeToken string `json:"merge_token"`
}

func (s *Server) handleMergeConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "Sign-in provider unavailable")
		return
	}
	var request mergeRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	if request.MergeToken == "" {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "merge_token is required")
		return
	}
	result, err := s.oidc.ConfirmMerge(r.Context(), request.MergeToken)
	if err != nil {
		s.writeMergeError(w, r, err)
		return
	}
	setSessionCookie(w, result.SessionToken, result.SessionExpiresAt)
	httpx.WriteJSON(w, http.StatusOK, map[string]string{})
}

func (s *Server) handleMergeDecline(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.oidc == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "Sign-in provider unavailable")
		return
	}
	var request mergeRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	if request.MergeToken == "" {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "merge_token is required")
		return
	}
	if err := s.oidc.DeclineMerge(r.Context(), request.MergeToken); err != nil {
		s.writeMergeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) writeMergeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, service.ErrValidation) {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "Invalid or expired merge token")
		return
	}
	s.writeOIDCError(w, r, err)
}

func (s *Server) writeOIDCError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, service.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Not found")
	case errors.Is(err, service.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "Sign-in provider unavailable")
	case errors.Is(err, service.ErrValidation):
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "Sign-in failed")
	default:
		s.writeServiceError(w, r, err)
	}
}
