package server

import (
	"net/http"
	"strings"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
)

func (s *Server) handleGetLeaderboard(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	sport := strings.TrimSpace(r.URL.Query().Get("sport"))
	format := strings.TrimSpace(r.URL.Query().Get("format"))
	if s.ratings == nil {
		s.writeServiceError(w, r, service.ErrUnavailable)
		return
	}
	state := authStateFromContext(r.Context())
	board, err := s.ratings.Leaderboard(r.Context(), state.User.ID, groupID, sport, format)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, board)
}
