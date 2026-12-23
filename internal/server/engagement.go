package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/engagement"
)

type notificationListResponse struct {
	Notifications []engagement.Notification `json:"notifications"`
}

func (s *Server) handleGetRivalries(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	sport := strings.TrimSpace(r.URL.Query().Get("sport"))
	format := strings.TrimSpace(r.URL.Query().Get("format"))
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	result, err := s.engagement.Rivalries(r.Context(), state.User.ID, groupID, sport, format)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetXP(w http.ResponseWriter, r *http.Request) {
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	result, err := s.engagement.XP(r.Context(), state.User.ID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetAchievements(w http.ResponseWriter, r *http.Request) {
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	result, err := s.engagement.Achievements(r.Context(), state.User.ID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetStreak(w http.ResponseWriter, r *http.Request) {
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	result, err := s.engagement.Streak(r.Context(), state.User.ID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetRecap(w http.ResponseWriter, r *http.Request) {
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	result, err := s.engagement.Recap(r.Context(), state.User.ID, strings.TrimSpace(r.URL.Query().Get("week")))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	targetID, err := uuid.Parse(mux.Vars(r)["id"])
	if err != nil || targetID == uuid.Nil {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Not found")
		return
	}
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	result, err := s.engagement.Profile(r.Context(), state.User.ID, targetID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "limit must be a positive integer")
			return
		}
		limit = parsed
	}
	state := authStateFromContext(r.Context())
	notifications, err := s.engagement.ListNotifications(r.Context(), state.User.ID, limit)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, notificationListResponse{Notifications: notifications})
}

func (s *Server) handleReadNotification(w http.ResponseWriter, r *http.Request) {
	notificationID, err := uuid.Parse(mux.Vars(r)["id"])
	if err != nil || notificationID == uuid.Nil {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Not found")
		return
	}
	if s.engagement == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	if err := s.engagement.MarkNotificationRead(r.Context(), state.User.ID, notificationID); err != nil {
		if errors.Is(err, service.ErrUnauthenticated) {
			clearSessionCookie(w)
		}
		s.writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
