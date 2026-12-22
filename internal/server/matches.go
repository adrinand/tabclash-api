package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service/matches"
)

const (
	sseHeartbeatInterval = 15 * time.Second
	sseWriteTimeout      = 10 * time.Second
	sseMaxLifetime       = 30 * time.Minute
	matchStreamRoute     = "/api/matches/{id}/stream"
	shareStreamRoute     = "/api/matches/share/{token}/stream"
)

type createMatchRequest struct {
	Sport    string `json:"sport"`
	Format   string `json:"format"`
	BestOf   *int   `json:"best_of"`
	Friendly bool   `json:"friendly"`
}

type shareMatchRequest struct {
	Regenerate bool `json:"regenerate"`
}

type joinMatchRequest struct {
	Side string `json:"side"`
}

type submitResultRequest struct {
	Final []int           `json:"final"`
	Games json.RawMessage `json:"games"`
}

func (s *Server) handleCreateGroupMatch(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	var request createMatchRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	state := authStateFromContext(r.Context())
	detail, err := s.matches.CreateGroupMatch(r.Context(), state.User.ID, groupID, matches.CreateInput{
		Sport:    request.Sport,
		Format:   request.Format,
		BestOf:   request.BestOf,
		Friendly: request.Friendly,
	})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, detail)
}

func (s *Server) handleListGroupMatches(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	params, ok := parseListParams(w, r, true)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	page, err := s.matches.ListGroupMatches(r.Context(), state.User.ID, groupID, params)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (s *Server) handleListMyMatches(w http.ResponseWriter, r *http.Request) {
	params, ok := parseListParams(w, r, false)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	page, err := s.matches.ListMyMatches(r.Context(), state.User.ID, params)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (s *Server) handleGetMatch(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	detail, err := s.matches.Get(r.Context(), state.User.ID, matchID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (s *Server) handleShareMatch(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	var request shareMatchRequest
	if r.ContentLength != 0 {
		if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
			httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
			return
		}
	}
	state := authStateFromContext(r.Context())
	response, err := s.matches.Share(r.Context(), state.User.ID, matchID, request.Regenerate)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, response)
}

func (s *Server) handlePreviewMatch(w http.ResponseWriter, r *http.Request) {
	preview, err := s.matches.Preview(r.Context(), mux.Vars(r)["token"])
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, preview)
}

func (s *Server) handleJoinMatch(w http.ResponseWriter, r *http.Request) {
	var request joinMatchRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	state := authStateFromContext(r.Context())
	detail, err := s.matches.Join(r.Context(), state.User.ID, mux.Vars(r)["token"], request.Side)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func (s *Server) handleMatchStream(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	updates, unsubscribe, err := s.matches.SubscribeMatch(r.Context(), state.User.ID, matchID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	defer unsubscribe()
	s.serveMatchStream(w, r, updates)
}

func (s *Server) handleShareStream(w http.ResponseWriter, r *http.Request) {
	updates, unsubscribe, err := s.matches.SubscribeShare(r.Context(), mux.Vars(r)["token"])
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	defer unsubscribe()
	s.serveMatchStream(w, r, updates)
}

func (s *Server) serveMatchStream(w http.ResponseWriter, r *http.Request, updates <-chan matches.Update) {
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.logger.WarnContext(r.Context(), "clear stream read deadline failed", "error", err)
	}
	setWriteDeadline := func() bool {
		if err := controller.SetWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			s.logger.WarnContext(r.Context(), "set stream write deadline failed", "error", err)
			return false
		}
		return true
	}
	write := func(payload string) bool {
		if !setWriteDeadline() {
			return false
		}
		if _, err := io.WriteString(w, payload); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	if !setWriteDeadline() {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !write("retry: 3000\n\n: connected\n\n") {
		return
	}

	heartbeat := time.NewTicker(sseHeartbeatInterval)
	defer heartbeat.Stop()
	lifetime := time.NewTimer(sseMaxLifetime)
	defer lifetime.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-lifetime.C:
			return
		case update, ok := <-updates:
			if !ok {
				return
			}
			data, err := json.Marshal(update)
			if err != nil {
				return
			}
			if !write(fmt.Sprintf("event: match_updated\ndata: %s\n\n", data)) {
				return
			}
		case <-heartbeat.C:
			if !write(": keepalive\n\n") {
				return
			}
		}
	}
}

func (s *Server) handleSubmitResult(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	var request submitResultRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	input, apiErr := parseResultInput(editScoreRequest(request))
	if apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	state := authStateFromContext(r.Context())
	response, err := s.matches.SubmitResult(r.Context(), state.User.ID, matchID, input)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, response)
}

type disputeRequest struct {
	Reason string `json:"reason"`
}

type resolveMatchRequest struct {
	Resolution string `json:"resolution"`
}

type editScoreRequest struct {
	Final []int           `json:"final"`
	Games json.RawMessage `json:"games"`
}

type editMatchRequest struct {
	Score *editScoreRequest `json:"score"`
	State *string           `json:"state"`
}

func parseResultInput(request editScoreRequest) (matches.ResultInput, *httpx.HTTPError) {
	input := matches.ResultInput{Final: request.Final}
	if gamesRaw := bytes.TrimSpace(request.Games); len(gamesRaw) > 0 && string(gamesRaw) != "null" {
		input.GamesPresent = true
		if err := json.Unmarshal(gamesRaw, &input.Games); err != nil {
			return matches.ResultInput{}, &httpx.HTTPError{
				Status:  http.StatusBadRequest,
				Code:    httpx.CodeValidationError,
				Message: "games must be an array of score pairs",
			}
		}
	}
	return input, nil
}

func (s *Server) handleConfirmResult(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	response, err := s.matches.Confirm(r.Context(), state.User.ID, matchID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, response)
}

func (s *Server) handleDisputeResult(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	var request disputeRequest
	if r.ContentLength != 0 {
		if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
			httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
			return
		}
	}
	state := authStateFromContext(r.Context())
	response, err := s.matches.Dispute(r.Context(), state.User.ID, matchID, matches.DisputeInput{Reason: request.Reason})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, response)
}

func (s *Server) handleResolveMatch(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	var request resolveMatchRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	state := authStateFromContext(r.Context())
	response, err := s.matches.Resolve(r.Context(), state.User.ID, matchID, matches.ResolveInput{Resolution: request.Resolution})
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, response)
}

func (s *Server) handleEditMatch(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	var request editMatchRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	input := matches.EditInput{State: request.State}
	if request.Score != nil {
		score, apiErr := parseResultInput(*request.Score)
		if apiErr != nil {
			httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
			return
		}
		input.Score = &score
	}
	state := authStateFromContext(r.Context())
	detail, err := s.matches.Edit(r.Context(), state.User.ID, matchID, input)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, detail)
}

func parseListParams(w http.ResponseWriter, r *http.Request, withFilters bool) (matches.ListParams, bool) {
	query := r.URL.Query()
	var params matches.ListParams
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 {
			httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "limit must be a positive integer")
			return matches.ListParams{}, false
		}
		params.Limit = limit
	}
	params.Cursor = query.Get("cursor")
	if withFilters {
		params.Sport = query.Get("sport")
		params.Format = query.Get("format")
		params.State = query.Get("state")
		if raw := strings.TrimSpace(query.Get("player")); raw != "" {
			playerID, err := uuid.Parse(raw)
			if err != nil || playerID == uuid.Nil {
				httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "player must be a valid UUID")
				return matches.ListParams{}, false
			}
			params.Player = &playerID
		}
	}
	return params, true
}

func matchIDFromRequest(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	matchID, err := uuid.Parse(mux.Vars(r)["id"])
	if err != nil || matchID == uuid.Nil {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Not found")
		return uuid.Nil, false
	}
	return matchID, true
}
