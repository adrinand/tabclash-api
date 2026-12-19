package server

import (
	"errors"
	"net/http"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
)

type leaderboardOptInRequest struct {
	LeaderboardOptIn *bool `json:"leaderboard_opt_in"`
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	state := authStateFromContext(r.Context())
	if err := s.auth.Logout(r.Context(), state.Session.ID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLogoutAll(w http.ResponseWriter, r *http.Request) {
	state := authStateFromContext(r.Context())
	if err := s.auth.LogoutAll(r.Context(), state.User.ID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	state := authStateFromContext(r.Context())
	me, err := s.auth.Me(r.Context(), state.User.ID)
	if err != nil {
		if errors.Is(err, service.ErrUnauthenticated) {
			clearSessionCookie(w)
		}
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, me)
}

func (s *Server) handleLeaderboardOptIn(w http.ResponseWriter, r *http.Request) {
	var request leaderboardOptInRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	if request.LeaderboardOptIn == nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "leaderboard_opt_in is required")
		return
	}

	state := authStateFromContext(r.Context())
	me, err := s.auth.UpdateLeaderboardOptIn(r.Context(), state.User.ID, *request.LeaderboardOptIn)
	if err != nil {
		if errors.Is(err, service.ErrUnauthenticated) {
			clearSessionCookie(w)
		}
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, me)
}

func (s *Server) handleDeleteMe(w http.ResponseWriter, r *http.Request) {
	state := authStateFromContext(r.Context())
	if err := s.auth.DeleteAccount(r.Context(), state.User.ID, state.Session.CreatedAt); err != nil {
		if errors.Is(err, service.ErrUnauthenticated) {
			clearSessionCookie(w)
		}
		s.writeServiceError(w, r, err)
		return
	}
	clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
