package server

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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
	sseRevalidatePeriod  = 5 * time.Minute
	sseOpenLifetimeMin   = 27 * time.Minute
	sseOpenLifetimeMax   = 30 * time.Minute
	sseQuietLifetimeMin  = 45 * time.Second
	sseQuietLifetimeMax  = 60 * time.Second
	sseRetryMinMillis    = 2000
	sseRetryMaxMillis    = 5000
	matchStreamRoute     = "/api/matches/{id}/stream"
)

type createMatchRequest struct {
	Sport    string `json:"sport"`
	Format   string `json:"format"`
	BestOf   *int   `json:"best_of"`
	Friendly bool   `json:"friendly"`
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

func (s *Server) handleJoinMatch(w http.ResponseWriter, r *http.Request) {
	matchID, ok := matchIDFromRequest(w, r)
	if !ok {
		return
	}
	var request joinMatchRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	state := authStateFromContext(r.Context())
	detail, err := s.matches.Join(r.Context(), state.User.ID, matchID, request.Side)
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
	stream, err := s.matches.SubscribeMatch(r.Context(), state.User.ID, state.Session.ID, matchID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	defer stream.Unsubscribe()
	s.serveMatchStream(w, r, stream, state.User.ID, state.Session.ID, state.Session.ExpiresAt, matchID)
}

type sseWriter struct {
	request    *http.Request
	response   http.ResponseWriter
	controller *http.ResponseController
	logger     *slog.Logger
}

func (s *Server) newSSEWriter(w http.ResponseWriter, r *http.Request) (*sseWriter, bool) {
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.logger.WarnContext(r.Context(), "clear stream read deadline failed", "error", err)
	}
	if err := controller.SetWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		s.logger.WarnContext(r.Context(), "set stream write deadline failed", "error", err)
		return nil, false
	}
	return &sseWriter{
		request:    r,
		response:   w,
		controller: controller,
		logger:     s.logger,
	}, true
}

func (w *sseWriter) write(payload string) bool {
	if err := w.controller.SetWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.logger.WarnContext(w.request.Context(), "set stream write deadline failed", "error", err)
		return false
	}
	if _, err := io.WriteString(w.response, payload); err != nil {
		return false
	}
	return w.controller.Flush() == nil
}

func (s *Server) serveMatchStream(w http.ResponseWriter, r *http.Request, stream matches.MatchStream, actorID uuid.UUID, sessionID []byte, sessionExpiresAt time.Time, matchID uuid.UUID) {
	sse, ok := s.newSSEWriter(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if !sse.write(fmt.Sprintf("retry: %d\n\n: connected\n\n", sseRetryMillis())) {
		return
	}
	if !sse.write(fmt.Sprintf("event: match_updated\ndata: %s\n\n", stream.Initial.JSON)) {
		return
	}
	lastRevision := stream.Initial.Revision

	now := time.Now()
	deadline := now.Add(sseLifetime(stream.Initial.State))
	nonOpenArmed := stream.Initial.State != matches.StateOpen
	lifetime := time.NewTimer(time.Until(deadline))
	defer lifetime.Stop()

	heartbeat := time.NewTicker(sseHeartbeatInterval)
	defer heartbeat.Stop()
	revalidate := time.NewTicker(sseRevalidatePeriod)
	defer revalidate.Stop()

	var sessionExpiry <-chan time.Time
	if !sessionExpiresAt.IsZero() {
		sessionTimer := time.NewTimer(time.Until(sessionExpiresAt))
		defer sessionTimer.Stop()
		sessionExpiry = sessionTimer.C
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-lifetime.C:
			return
		case <-sessionExpiry:
			return
		case <-revalidate.C:
			ctx, cancel := context.WithTimeout(r.Context(), sseWriteTimeout)
			err := s.matches.RevalidateMatchStream(ctx, actorID, sessionID, matchID)
			cancel()
			if err != nil {
				return
			}
		case update, ok := <-stream.Updates:
			if !ok {
				return
			}
			if update.Revision > 0 && update.Revision <= lastRevision {
				if isTerminalStreamState(update.State) {
					return
				}
				continue
			}
			if update.Revision > lastRevision {
				lastRevision = update.Revision
			}
			if !nonOpenArmed && update.State != matches.StateOpen {
				nonOpenArmed = true
				quietDeadline := time.Now().Add(jitterDuration(sseQuietLifetimeMin, sseQuietLifetimeMax))
				if quietDeadline.Before(deadline) {
					deadline = quietDeadline
					if !lifetime.Stop() {
						select {
						case <-lifetime.C:
						default:
						}
					}
					lifetime.Reset(time.Until(deadline))
				}
			}
			if !sse.write(fmt.Sprintf("event: match_updated\ndata: %s\n\n", update.JSON)) {
				return
			}
			if isTerminalStreamState(update.State) {
				return
			}
		case <-heartbeat.C:
			if !sse.write(": keepalive\n\n") {
				return
			}
		}
	}
}

func sseRetryMillis() int {
	return randomIntInclusive(sseRetryMinMillis, sseRetryMaxMillis)
}

func sseLifetime(state string) time.Duration {
	if state == matches.StateOpen {
		return jitterDuration(sseOpenLifetimeMin, sseOpenLifetimeMax)
	}
	return jitterDuration(sseQuietLifetimeMin, sseQuietLifetimeMax)
}

func jitterDuration(minimum, maximum time.Duration) time.Duration {
	if maximum <= minimum {
		return minimum
	}
	return minimum + time.Duration(randomIntInclusive(0, int(maximum-minimum)))
}

func randomIntInclusive(minimum, maximum int) int {
	if maximum <= minimum {
		return minimum
	}
	var buf [8]byte
	if _, err := cryptorand.Read(buf[:]); err != nil {
		return minimum
	}
	span := maximum - minimum + 1
	// #nosec G115 -- both operands are bounded positive jitter spans.
	offset := binary.LittleEndian.Uint64(buf[:]) % uint64(span)
	// #nosec G115 -- offset is strictly less than span.
	return minimum + int(offset)
}

func isTerminalStreamState(state string) bool {
	return state == matches.StateValid || state == matches.StateVoided || state == matches.StateExpired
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
