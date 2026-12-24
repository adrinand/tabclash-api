package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/config"
	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/auth"
	"github.com/adrinand/tabclash-api/internal/service/matches"
)

type fakeMatchService struct {
	createGroup           func(ctx context.Context, actorID, groupID uuid.UUID, input matches.CreateInput) (matches.MatchDetail, error)
	listGroup             func(ctx context.Context, actorID, groupID uuid.UUID, params matches.ListParams) (matches.MatchPage, error)
	listMy                func(ctx context.Context, actorID uuid.UUID, params matches.ListParams) (matches.MatchPage, error)
	get                   func(ctx context.Context, actorID, matchID uuid.UUID) (matches.MatchDetail, error)
	join                  func(ctx context.Context, actorID, matchID uuid.UUID, side string) (matches.MatchDetail, error)
	submitResult          func(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResultInput) (matches.ResultResponse, error)
	confirm               func(ctx context.Context, actorID, matchID uuid.UUID) (matches.ResultResponse, error)
	dispute               func(ctx context.Context, actorID, matchID uuid.UUID, input matches.DisputeInput) (matches.DisputeResponse, error)
	resolve               func(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResolveInput) (matches.ResultResponse, error)
	edit                  func(ctx context.Context, actorID, matchID uuid.UUID, input matches.EditInput) (matches.MatchDetail, error)
	subscribeMatch        func(ctx context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) (matches.MatchStream, error)
	revalidateMatchStream func(ctx context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) error
}

func (f *fakeMatchService) CreateGroupMatch(ctx context.Context, actorID, groupID uuid.UUID, input matches.CreateInput) (matches.MatchDetail, error) {
	if f.createGroup == nil {
		return matches.MatchDetail{}, nil
	}
	return f.createGroup(ctx, actorID, groupID, input)
}

func (f *fakeMatchService) ListGroupMatches(ctx context.Context, actorID, groupID uuid.UUID, params matches.ListParams) (matches.MatchPage, error) {
	if f.listGroup == nil {
		return matches.MatchPage{}, nil
	}
	return f.listGroup(ctx, actorID, groupID, params)
}

func (f *fakeMatchService) ListMyMatches(ctx context.Context, actorID uuid.UUID, params matches.ListParams) (matches.MatchPage, error) {
	if f.listMy == nil {
		return matches.MatchPage{}, nil
	}
	return f.listMy(ctx, actorID, params)
}

func (f *fakeMatchService) Get(ctx context.Context, actorID, matchID uuid.UUID) (matches.MatchDetail, error) {
	if f.get == nil {
		return matches.MatchDetail{}, nil
	}
	return f.get(ctx, actorID, matchID)
}

func (f *fakeMatchService) Join(ctx context.Context, actorID, matchID uuid.UUID, side string) (matches.MatchDetail, error) {
	if f.join == nil {
		return matches.MatchDetail{}, nil
	}
	return f.join(ctx, actorID, matchID, side)
}

func (f *fakeMatchService) SubmitResult(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResultInput) (matches.ResultResponse, error) {
	if f.submitResult == nil {
		return matches.ResultResponse{}, nil
	}
	return f.submitResult(ctx, actorID, matchID, input)
}

func (f *fakeMatchService) Confirm(ctx context.Context, actorID, matchID uuid.UUID) (matches.ResultResponse, error) {
	if f.confirm == nil {
		return matches.ResultResponse{}, nil
	}
	return f.confirm(ctx, actorID, matchID)
}

func (f *fakeMatchService) Dispute(ctx context.Context, actorID, matchID uuid.UUID, input matches.DisputeInput) (matches.DisputeResponse, error) {
	if f.dispute == nil {
		return matches.DisputeResponse{}, nil
	}
	return f.dispute(ctx, actorID, matchID, input)
}

func (f *fakeMatchService) Resolve(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResolveInput) (matches.ResultResponse, error) {
	if f.resolve == nil {
		return matches.ResultResponse{}, nil
	}
	return f.resolve(ctx, actorID, matchID, input)
}

func (f *fakeMatchService) Edit(ctx context.Context, actorID, matchID uuid.UUID, input matches.EditInput) (matches.MatchDetail, error) {
	if f.edit == nil {
		return matches.MatchDetail{}, nil
	}
	return f.edit(ctx, actorID, matchID, input)
}

func (f *fakeMatchService) SubscribeMatch(ctx context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) (matches.MatchStream, error) {
	if f.subscribeMatch == nil {
		updates := make(chan matches.StreamUpdate)
		close(updates)
		return matches.MatchStream{Updates: updates, Unsubscribe: func() {}}, nil
	}
	return f.subscribeMatch(ctx, actorID, sessionID, matchID)
}

func (f *fakeMatchService) RevalidateMatchStream(ctx context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) error {
	if f.revalidateMatchStream == nil {
		return nil
	}
	return f.revalidateMatchStream(ctx, actorID, sessionID, matchID)
}

func newMatchesTestServer(t *testing.T, matchesService MatchService) (*Server, auth.AuthState) {
	return newMatchesTestServerWithTimeout(t, matchesService, time.Second)
}

func newMatchesTestServerWithTimeout(t *testing.T, matchesService MatchService, requestTimeout time.Duration) (*Server, auth.AuthState) {
	return newMatchesTestServerWithServices(t, matchesService, nil, nil, requestTimeout)
}

func newMatchesTestServerWithServices(t *testing.T, matchesService MatchService, ratingsService RatingsService, engagementService EngagementService, requestTimeout time.Duration) (*Server, auth.AuthState) {
	t.Helper()
	_, _, state := sampleAuthState()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := config.Config{
		Port:                   8080,
		Env:                    "test",
		LogLevel:               slog.LevelDebug,
		RequestTimeout:         requestTimeout,
		ShutdownTimeout:        time.Second,
		SessionTTL:             720 * time.Hour,
		SessionRefreshInterval: time.Hour,
	}
	srv := New(cfg, logger, &fakeAccounts{state: state}, nil, nil, matchesService, ratingsService, engagementService)
	return srv, state
}

func TestMatchRoutesRequireAuth(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"
	matchID := "01900000-0000-7000-8000-000000000201"
	routes := []struct {
		name   string
		method string
		path   string
	}{
		{name: "create group match", method: http.MethodPost, path: "/api/groups/" + groupID + "/matches"},
		{name: "list group matches", method: http.MethodGet, path: "/api/groups/" + groupID + "/matches"},
		{name: "group leaderboards", method: http.MethodGet, path: "/api/groups/" + groupID + "/leaderboards"},
		{name: "group rivalries", method: http.MethodGet, path: "/api/groups/" + groupID + "/rivalries"},
		{name: "list my matches", method: http.MethodGet, path: "/api/me/matches"},
		{name: "get match", method: http.MethodGet, path: "/api/matches/" + matchID},
		{name: "stream match", method: http.MethodGet, path: "/api/matches/" + matchID + "/stream"},
		{name: "join match", method: http.MethodPost, path: "/api/matches/" + matchID + "/join"},
		{name: "submit result", method: http.MethodPost, path: "/api/matches/" + matchID + "/result"},
		{name: "confirm result", method: http.MethodPost, path: "/api/matches/" + matchID + "/confirm"},
		{name: "dispute result", method: http.MethodPost, path: "/api/matches/" + matchID + "/dispute"},
		{name: "resolve match", method: http.MethodPost, path: "/api/matches/" + matchID + "/resolve"},
		{name: "edit match", method: http.MethodPatch, path: "/api/matches/" + matchID},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			srv, _ := newMatchesTestServer(t, &fakeMatchService{})
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, httptest.NewRequest(route.method, route.path, nil))
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", recorder.Code)
			}
			if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != httpx.CodeUnauthorized {
				t.Errorf("code = %q, want unauthorized", envelope.Error.Code)
			}
		})
	}
}

func TestCreateMatchHandlers(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"
	submittedBy := uuid.MustParse("01900000-0000-7000-8000-000000000002")
	detail := matches.MatchDetail{
		Match: matches.Match{
			ID:          uuid.MustParse("01900000-0000-7000-8000-000000000201"),
			GroupID:     uuid.MustParse(groupID),
			CreatedBy:   uuid.MustParse("01900000-0000-7000-8000-000000000001"),
			SubmittedBy: &submittedBy,
			Sport:       matches.SportFoosball,
			Format:      matches.FormatSingles,
			State:       matches.StateOpen,
			BestOf:      3,
			Revision:    4,
			OpenSlots:   []string{matches.SideB},
		},
		Events: []matches.Event{},
	}

	t.Run("group create passes parsed input", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotActor, gotGroup uuid.UUID
		var gotInput matches.CreateInput
		fake.createGroup = func(_ context.Context, actorID, targetGroupID uuid.UUID, input matches.CreateInput) (matches.MatchDetail, error) {
			gotActor, gotGroup, gotInput = actorID, targetGroupID, input
			return detail, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/"+groupID+"/matches", "raw-token",
			`{"sport":"foosball","format":"singles","best_of":3}`))
		if recorder.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotGroup.String() != groupID || gotInput.Sport != matches.SportFoosball ||
			gotInput.Format != matches.FormatSingles || gotInput.BestOf == nil || *gotInput.BestOf != 3 {
			t.Errorf("call = actor %v group %v input %+v", gotActor, gotGroup, gotInput)
		}
		var body matches.MatchDetail
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if body.ID != detail.ID || body.Revision != detail.Revision || body.SubmittedBy == nil ||
			*body.SubmittedBy != submittedBy || len(body.OpenSlots) != 1 {
			t.Errorf("response = %+v", body)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode raw response: %v", err)
		}
		if _, ok := raw["share"]; ok {
			t.Error("create response unexpectedly includes share")
		}
		if _, ok := raw["share_token"]; ok {
			t.Error("create response unexpectedly includes share_token")
		}
	})

	t.Run("invalid bodies rejected before service", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			body string
		}{
			{path: "/api/groups/" + groupID + "/matches", body: `{"sport":"foosball","format":"singles","bogus":true}`},
			{path: "/api/groups/" + groupID + "/matches", body: `{"sport":"foosball","format":"singles","best_of":"any"}`},
			{path: "/api/groups/" + groupID + "/matches", body: `{"sport":"foosball"`},
			{path: "/api/groups/" + groupID + "/matches", body: `{"sport":"foosball","format":"singles","players":[]}`},
		} {
			fake := &fakeMatchService{}
			fake.createGroup = func(context.Context, uuid.UUID, uuid.UUID, matches.CreateInput) (matches.MatchDetail, error) {
				t.Error("group service called for invalid body")
				return matches.MatchDetail{}, nil
			}
			srv, _ := newMatchesTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, tc.path, "raw-token", tc.body))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("%s %s: status = %d, want 400", tc.path, tc.body, recorder.Code)
			}
		}
	})

	t.Run("invalid group id is 404", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.createGroup = func(context.Context, uuid.UUID, uuid.UUID, matches.CreateInput) (matches.MatchDetail, error) {
			t.Error("service called for invalid group id")
			return matches.MatchDetail{}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/bogus/matches", "raw-token",
			`{"sport":"foosball","format":"singles"}`))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})

	t.Run("service validation error is 400", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.createGroup = func(context.Context, uuid.UUID, uuid.UUID, matches.CreateInput) (matches.MatchDetail, error) {
			return matches.MatchDetail{}, service.ErrValidation
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/"+groupID+"/matches", "raw-token",
			`{"sport":"chess","format":"singles"}`))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400", recorder.Code)
		}
	})
}

func TestListMatchHandlers(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"
	playerID := "01900000-0000-7000-8000-000000000002"
	nextCursor := "next-1"
	page := matches.MatchPage{
		Matches:    []matches.Match{{ID: uuid.MustParse("01900000-0000-7000-8000-000000000201"), State: matches.StateOpen}},
		NextCursor: &nextCursor,
	}

	t.Run("group list passes filters and pagination", func(t *testing.T) {
		fake := &fakeMatchService{}
		var got paramsCapture
		fake.listGroup = func(_ context.Context, actorID, targetGroupID uuid.UUID, params matches.ListParams) (matches.MatchPage, error) {
			got = paramsCapture{actorID: actorID, groupID: targetGroupID, params: params}
			return page, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		path := "/api/groups/" + groupID + "/matches?limit=10&cursor=abc&sport=foosball&format=singles&state=open&player=" + playerID
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, path, "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if got.actorID != state.User.ID || got.groupID.String() != groupID || got.params.Limit != 10 || got.params.Cursor != "abc" ||
			got.params.Sport != "foosball" || got.params.Format != "singles" || got.params.State != "open" ||
			got.params.Player == nil || got.params.Player.String() != playerID {
			t.Errorf("captured = %+v", got)
		}
		var body matches.MatchPage
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(body.Matches) != 1 || body.NextCursor == nil || *body.NextCursor != nextCursor {
			t.Errorf("response = %+v", body)
		}
	})

	t.Run("my matches passes only pagination", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotActor uuid.UUID
		var gotParams matches.ListParams
		fake.listMy = func(_ context.Context, actorID uuid.UUID, params matches.ListParams) (matches.MatchPage, error) {
			gotActor, gotParams = actorID, params
			return matches.MatchPage{Matches: []matches.Match{}, NextCursor: nil}, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/me/matches?limit=5&cursor=c1&sport=ignored", "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotParams.Limit != 5 || gotParams.Cursor != "c1" || gotParams.Sport != "" {
			t.Errorf("captured actor %v params %+v", gotActor, gotParams)
		}
		var rawBody map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &rawBody); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if string(rawBody["next_cursor"]) != "null" {
			t.Errorf("next_cursor = %s, want null", rawBody["next_cursor"])
		}
	})

	t.Run("invalid limit or player is 400", func(t *testing.T) {
		for _, path := range []string{
			"/api/me/matches?limit=abc",
			"/api/me/matches?limit=0",
			"/api/groups/" + groupID + "/matches?player=not-a-uuid",
		} {
			fake := &fakeMatchService{}
			fake.listGroup = func(context.Context, uuid.UUID, uuid.UUID, matches.ListParams) (matches.MatchPage, error) {
				t.Error("service called for invalid query")
				return matches.MatchPage{}, nil
			}
			fake.listMy = func(context.Context, uuid.UUID, matches.ListParams) (matches.MatchPage, error) {
				t.Error("service called for invalid query")
				return matches.MatchPage{}, nil
			}
			srv, _ := newMatchesTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, path, "raw-token", ""))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400", path, recorder.Code)
			}
		}
	})

	t.Run("non-member group list is 404", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.listGroup = func(context.Context, uuid.UUID, uuid.UUID, matches.ListParams) (matches.MatchPage, error) {
			return matches.MatchPage{}, service.ErrNotFound
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/groups/"+groupID+"/matches", "raw-token", ""))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})
}

type paramsCapture struct {
	actorID uuid.UUID
	groupID uuid.UUID
	params  matches.ListParams
}

func TestGetMatchHandlers(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"
	targetID := uuid.MustParse(matchID)
	groupID := uuid.MustParse("01900000-0000-7000-8000-000000000010")
	creatorID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	submittedBy := uuid.MustParse("01900000-0000-7000-8000-000000000002")
	opponentID := uuid.MustParse("01900000-0000-7000-8000-000000000003")
	submittedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	t.Run("get match returns detail without share", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotActor, gotMatch uuid.UUID
		fake.get = func(_ context.Context, actorID, targetMatchID uuid.UUID) (matches.MatchDetail, error) {
			gotActor, gotMatch = actorID, targetMatchID
			return matches.MatchDetail{
				Match: matches.Match{
					ID:             targetMatchID,
					GroupID:        groupID,
					CreatedBy:      creatorID,
					SubmittedBy:    &submittedBy,
					Sport:          matches.SportFoosball,
					Format:         matches.FormatSingles,
					State:          matches.StateDisputed,
					BestOf:         1,
					Score:          &matches.Score{Final: []int{10, 7}},
					Friendly:       true,
					HasOpenDispute: true,
					Revision:       5,
					SubmittedAt:    &submittedAt,
					Participants: []matches.Participant{
						{UserID: creatorID, Name: "Ana", Side: matches.SideA, AcceptedAt: &submittedAt},
					},
					OpenSlots: []string{},
				},
				Events: []matches.Event{
					{ID: uuid.MustParse("01900000-0000-7000-8000-000000000301"), Type: "score_submitted", ActorID: &submittedBy, Data: json.RawMessage(`{}`), CreatedAt: submittedAt},
				},
				OpenDispute: &matches.Dispute{
					ID:        uuid.MustParse("01900000-0000-7000-8000-000000000401"),
					MatchID:   targetMatchID,
					OpenedBy:  opponentID,
					Reason:    "wrong score",
					Status:    matches.DisputeStatusOpen,
					CreatedAt: submittedAt.Add(time.Minute),
				},
				HeadToHead: &matches.HeadToHeadSnippet{
					GroupID: groupID, Sport: matches.SportFoosball, Format: matches.FormatSingles,
					Opponents: []matches.RivalryOpponent{{UserID: opponentID, Name: "Bob", Meetings: 2, Wins: 1, Losses: 1}},
				},
				CanResolve: true,
				CanEdit:    true,
			}, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/matches/"+matchID, "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotMatch != targetID {
			t.Errorf("call = actor %v match %v", gotActor, gotMatch)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		for _, removed := range []string{"share", "share_token"} {
			if _, ok := raw[removed]; ok {
				t.Errorf("detail response unexpectedly includes %q", removed)
			}
		}
		if string(raw["revision"]) != "5" {
			t.Errorf("revision = %s, want 5", raw["revision"])
		}
		var gotSubmittedBy uuid.UUID
		if err := json.Unmarshal(raw["submitted_by"], &gotSubmittedBy); err != nil || gotSubmittedBy != submittedBy {
			t.Errorf("submitted_by = %s, err=%v", raw["submitted_by"], err)
		}
		if string(raw["friendly"]) != "true" || string(raw["has_open_dispute"]) != "true" {
			t.Errorf("friendly=%s has_open_dispute=%s", raw["friendly"], raw["has_open_dispute"])
		}
		if _, ok := raw["open_dispute"]; !ok || string(raw["open_dispute"]) == "null" {
			t.Errorf("open_dispute = %s, want dispute", raw["open_dispute"])
		}
		if _, ok := raw["events"]; !ok {
			t.Error("detail response missing events")
		}
		if _, ok := raw["head_to_head"]; !ok {
			t.Error("detail response missing head_to_head")
		}
		if string(raw["can_resolve"]) != "true" || string(raw["can_edit"]) != "true" {
			t.Errorf("permission flags = can_resolve=%s can_edit=%s, want both true", raw["can_resolve"], raw["can_edit"])
		}
		var body matches.MatchDetail
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if body.ID != targetID || body.Revision != 5 || body.SubmittedBy == nil || *body.SubmittedBy != submittedBy ||
			body.OpenDispute == nil || body.HeadToHead == nil || len(body.Events) != 1 || !body.CanResolve || !body.CanEdit {
			t.Errorf("detail = %+v", body)
		}
	})

	t.Run("unsubmitted match includes null submitted_by and zero revision", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.get = func(_ context.Context, _, targetMatchID uuid.UUID) (matches.MatchDetail, error) {
			return matches.MatchDetail{
				Match:  matches.Match{ID: targetMatchID, State: matches.StateOpen, OpenSlots: []string{matches.SideA, matches.SideB}},
				Events: []matches.Event{},
			}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/matches/"+matchID, "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got, ok := raw["submitted_by"]; !ok || string(got) != "null" {
			t.Errorf("submitted_by = %s (present=%t), want null", got, ok)
		}
		if got, ok := raw["revision"]; !ok || string(got) != "0" {
			t.Errorf("revision = %s (present=%t), want 0", got, ok)
		}
		if _, ok := raw["share"]; ok {
			t.Error("detail response unexpectedly includes share")
		}
		if string(raw["can_resolve"]) != "false" || string(raw["can_edit"]) != "false" {
			t.Errorf("permission flags = can_resolve=%s can_edit=%s, want both false", raw["can_resolve"], raw["can_edit"])
		}
	})

	t.Run("invalid match id is 404", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.get = func(context.Context, uuid.UUID, uuid.UUID) (matches.MatchDetail, error) {
			t.Error("service called for invalid id")
			return matches.MatchDetail{}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/matches/bogus", "raw-token", ""))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})

	t.Run("accept endpoint does not exist", func(t *testing.T) {
		fake := &fakeMatchService{}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/accept", "raw-token", `{}`))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})
}

func TestJoinMatchHandlers(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"
	targetID := uuid.MustParse(matchID)

	t.Run("join passes match id and side and returns detail", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotActor, gotMatch uuid.UUID
		var gotSide string
		fake.join = func(_ context.Context, actorID, targetMatchID uuid.UUID, side string) (matches.MatchDetail, error) {
			gotActor, gotMatch, gotSide = actorID, targetMatchID, side
			return matches.MatchDetail{
				Match:  matches.Match{ID: targetMatchID, State: matches.StateOpen, Revision: 8, OpenSlots: []string{}},
				Events: []matches.Event{},
			}, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/join", "raw-token", `{"side":"B"}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotMatch != targetID || gotSide != matches.SideB {
			t.Errorf("call = actor %v match %v side %q", gotActor, gotMatch, gotSide)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if string(raw["revision"]) != "8" {
			t.Errorf("revision = %s, want 8", raw["revision"])
		}
		if _, ok := raw["share"]; ok {
			t.Error("join response unexpectedly includes share")
		}
		var body matches.MatchDetail
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if body.ID != targetID || body.Revision != 8 {
			t.Errorf("response = %+v", body)
		}
	})

	t.Run("invalid match id is 404", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.join = func(context.Context, uuid.UUID, uuid.UUID, string) (matches.MatchDetail, error) {
			t.Error("service called for invalid match id")
			return matches.MatchDetail{}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/bogus/join", "raw-token", `{"side":"B"}`))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})

	t.Run("invalid bodies rejected before service", func(t *testing.T) {
		for _, body := range []string{
			`{"side":"B","bogus":1}`,
			`{"side":`,
			`not-json`,
			``,
		} {
			fake := &fakeMatchService{}
			fake.join = func(context.Context, uuid.UUID, uuid.UUID, string) (matches.MatchDetail, error) {
				t.Errorf("service called for invalid body %q", body)
				return matches.MatchDetail{}, nil
			}
			srv, _ := newMatchesTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/join", "raw-token", body))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("body %q: status = %d, want 400; body=%s", body, recorder.Code, recorder.Body.String())
			}
		}
	})

	t.Run("missing JSON header rejected before service", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.join = func(context.Context, uuid.UUID, uuid.UUID, string) (matches.MatchDetail, error) {
			t.Error("service called without JSON header")
			return matches.MatchDetail{}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		req := httptest.NewRequest(http.MethodPost, "/api/matches/"+matchID+"/join", strings.NewReader(`{"side":"B"}`))
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400", recorder.Code)
		}
	})

	t.Run("service errors map to status", func(t *testing.T) {
		cases := []struct {
			name   string
			body   string
			err    error
			status int
			code   string
		}{
			{name: "missing side validation", body: `{}`, err: service.ErrValidation, status: http.StatusBadRequest, code: httpx.CodeValidationError},
			{name: "unknown match", body: `{"side":"B"}`, err: service.ErrNotFound, status: http.StatusNotFound, code: httpx.CodeNotFound},
			{name: "closed match", body: `{"side":"A"}`, err: service.ErrConflict, status: http.StatusConflict, code: httpx.CodeConflict},
			{name: "broker unavailable", body: `{"side":"B"}`, err: service.ErrUnavailable, status: http.StatusServiceUnavailable, code: httpx.CodeServiceUnavailable},
			{name: "non-member forbidden", body: `{"side":"B"}`, err: service.ErrForbidden, status: http.StatusForbidden, code: httpx.CodeForbidden},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fake := &fakeMatchService{}
				called := false
				fake.join = func(context.Context, uuid.UUID, uuid.UUID, string) (matches.MatchDetail, error) {
					called = true
					return matches.MatchDetail{}, tc.err
				}
				srv, _ := newMatchesTestServer(t, fake)
				recorder := httptest.NewRecorder()
				srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/join", "raw-token", tc.body))
				if recorder.Code != tc.status {
					t.Errorf("status = %d, want %d; body=%s", recorder.Code, tc.status, recorder.Body.String())
				}
				if !called {
					t.Error("join service was not called")
				}
				if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != tc.code {
					t.Errorf("code = %q, want %q", envelope.Error.Code, tc.code)
				}
			})
		}
	})
}

func TestRemovedShareRoutesAreNotFound(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"
	cases := []struct {
		name          string
		method        string
		path          string
		authenticated bool
	}{
		{name: "share match", method: http.MethodPost, path: "/api/matches/" + matchID + "/share", authenticated: true},
		{name: "preview share", method: http.MethodGet, path: "/api/matches/share/token-1"},
		{name: "stream share", method: http.MethodGet, path: "/api/matches/share/token-1/stream"},
		{name: "join share", method: http.MethodPost, path: "/api/matches/share/token-1/join", authenticated: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newMatchesTestServer(t, &fakeMatchService{})
			var req *http.Request
			if tc.authenticated {
				body := ""
				if tc.method == http.MethodPost {
					body = `{}`
				}
				req = groupJSONRequest(tc.method, tc.path, "raw-token", body)
			} else {
				req = httptest.NewRequest(tc.method, tc.path, nil)
			}
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, req)
			if recorder.Code != http.StatusNotFound {
				t.Errorf("status = %d, want 404; body=%s", recorder.Code, recorder.Body.String())
			}
			if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != httpx.CodeNotFound {
				t.Errorf("code = %q, want not_found", envelope.Error.Code)
			}
		})
	}
}

func TestSubmitResultHandler(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"

	t.Run("bo1 captures final without games and encodes null preview", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotActor, gotMatch uuid.UUID
		var gotInput matches.ResultInput
		fake.submitResult = func(_ context.Context, actorID, targetMatchID uuid.UUID, input matches.ResultInput) (matches.ResultResponse, error) {
			gotActor, gotMatch, gotInput = actorID, targetMatchID, input
			return matches.ResultResponse{
				Match:   matches.ResultMatch{ID: targetMatchID, State: matches.StatePending},
				Preview: nil,
			}, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/result", "raw-token", `{"final":[10,7]}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotMatch.String() != matchID || len(gotInput.Final) != 2 ||
			gotInput.Final[0] != 10 || gotInput.Final[1] != 7 || gotInput.GamesPresent || gotInput.Games != nil {
			t.Errorf("captured = actor %v match %v input %+v", gotActor, gotMatch, gotInput)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if string(raw["preview"]) != "null" {
			t.Errorf("preview = %s, want null", raw["preview"])
		}
		var result matches.ResultResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		if result.Match.ID.String() != matchID || result.Match.State != matches.StatePending {
			t.Errorf("result = %+v", result)
		}
	})

	t.Run("bo3 captures games", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotInput matches.ResultInput
		fake.submitResult = func(_ context.Context, _ uuid.UUID, targetMatchID uuid.UUID, input matches.ResultInput) (matches.ResultResponse, error) {
			gotInput = input
			return matches.ResultResponse{Match: matches.ResultMatch{ID: targetMatchID, State: matches.StatePending}}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/result", "raw-token",
			`{"final":[2,1],"games":[[11,9],[11,13],[11,7]]}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if !gotInput.GamesPresent || len(gotInput.Games) != 3 || gotInput.Games[1][0] != 11 || gotInput.Games[1][1] != 13 ||
			len(gotInput.Final) != 2 || gotInput.Final[0] != 2 || gotInput.Final[1] != 1 {
			t.Errorf("captured input = %+v", gotInput)
		}
	})

	t.Run("invalid bodies are 400", func(t *testing.T) {
		for _, body := range []string{
			`{"final":[10,7],"bogus":true}`,
			`{"final":[10,"7"]}`,
			`{"final":[10,7],"games":[10,7]}`,
			`{"final":[10,7],"games":"nope"}`,
			`not-json`,
		} {
			fake := &fakeMatchService{}
			fake.submitResult = func(context.Context, uuid.UUID, uuid.UUID, matches.ResultInput) (matches.ResultResponse, error) {
				t.Errorf("service called for invalid body %s", body)
				return matches.ResultResponse{}, nil
			}
			srv, _ := newMatchesTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/result", "raw-token", body))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400", body, recorder.Code)
			}
		}
	})

	t.Run("invalid match id is 404", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.submitResult = func(context.Context, uuid.UUID, uuid.UUID, matches.ResultInput) (matches.ResultResponse, error) {
			t.Error("service called for invalid id")
			return matches.ResultResponse{}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/bogus/result", "raw-token", `{"final":[10,7]}`))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})

	t.Run("service errors map to status", func(t *testing.T) {
		cases := []struct {
			err    error
			status int
		}{
			{err: service.ErrValidation, status: http.StatusBadRequest},
			{err: service.ErrConflict, status: http.StatusConflict},
			{err: service.ErrNotFound, status: http.StatusNotFound},
			{err: service.ErrForbidden, status: http.StatusForbidden},
		}
		for _, tc := range cases {
			fake := &fakeMatchService{}
			fake.submitResult = func(context.Context, uuid.UUID, uuid.UUID, matches.ResultInput) (matches.ResultResponse, error) {
				return matches.ResultResponse{}, tc.err
			}
			srv, _ := newMatchesTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/result", "raw-token", `{"final":[10,7]}`))
			if recorder.Code != tc.status {
				t.Errorf("error %v: status = %d, want %d", tc.err, recorder.Code, tc.status)
			}
		}
	})
}

func readSSELine(t *testing.T, reader *bufio.Reader, want string) {
	t.Helper()
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read SSE line: %v", err)
	}
	if line != want {
		t.Fatalf("SSE line = %q, want %q", line, want)
	}
}

func assertSSEConnected(t *testing.T, response *http.Response) *bufio.Reader {
	t.Helper()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if got := response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", got)
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := response.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", got)
	}
	reader := bufio.NewReader(response.Body)
	retryLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read retry line: %v", err)
	}
	if !strings.HasPrefix(retryLine, "retry: ") || !strings.HasSuffix(retryLine, "\n") {
		t.Fatalf("retry line = %q, want retry: <millis>", retryLine)
	}
	retryMillis, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(retryLine, "retry: ")))
	if err != nil || retryMillis < 2000 || retryMillis > 5000 {
		t.Errorf("retry line = %q, want 2000-5000ms", retryLine)
	}
	readSSELine(t, reader, "\n")
	readSSELine(t, reader, ": connected\n")
	readSSELine(t, reader, "\n")
	return reader
}

func readMatchStreamEvent(t *testing.T, reader *bufio.Reader) []byte {
	t.Helper()
	readSSELine(t, reader, "event: match_updated\n")
	dataLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read data line: %v", err)
	}
	if !strings.HasPrefix(dataLine, "data: ") || !strings.HasSuffix(dataLine, "\n") {
		t.Fatalf("data line = %q, want data: <json>", dataLine)
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(dataLine, "data: "), "\n")
	readSSELine(t, reader, "\n")
	return []byte(payload)
}

func testMatchStreamUpdate(t *testing.T, matchID uuid.UUID, state string, revision int64, compact *matches.CompactMatch) matches.StreamUpdate {
	t.Helper()
	data, err := json.Marshal(matches.Snapshot{MatchID: matchID, State: state, Revision: revision, Match: compact})
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	return matches.StreamUpdate{State: state, Revision: revision, JSON: data}
}

func decodeMatchStreamSnapshot(t *testing.T, data []byte) matches.Snapshot {
	t.Helper()
	var snapshot matches.Snapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatalf("decode snapshot %q: %v", data, err)
	}
	return snapshot
}

func TestMatchStreamHandlers(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"
	targetID := uuid.MustParse(matchID)
	playerID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	submittedBy := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	eventID := uuid.MustParse("01900000-0000-7000-8000-000000000301")
	submittedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	t.Run("authenticated stream sends initial snapshot and live updates past timeouts", func(t *testing.T) {
		fake := &fakeMatchService{}
		updates := make(chan matches.StreamUpdate, 2)
		unsubscribed := make(chan struct{}, 1)
		type subscribeCall struct {
			actorID   uuid.UUID
			sessionID []byte
			matchID   uuid.UUID
		}
		calls := make(chan subscribeCall, 1)
		initial := testMatchStreamUpdate(t, targetID, matches.StateOpen, 2, &matches.CompactMatch{
			Participants: []matches.CompactParticipant{{UserID: playerID, Name: "Ana", Side: matches.SideA}},
			OpenSlots:    []string{matches.SideB},
			Events:       []matches.CompactEvent{},
		})
		fake.subscribeMatch = func(_ context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) (matches.MatchStream, error) {
			calls <- subscribeCall{actorID: actorID, sessionID: append([]byte(nil), sessionID...), matchID: matchID}
			return matches.MatchStream{
				Initial:     initial,
				Updates:     updates,
				Unsubscribe: func() { unsubscribed <- struct{}{} },
			}, nil
		}
		srv, state := newMatchesTestServerWithTimeout(t, fake, 30*time.Millisecond)
		httpServer := httptest.NewUnstartedServer(srv.Handler())
		httpServer.Config.ReadTimeout = 30 * time.Millisecond
		httpServer.Config.WriteTimeout = 30 * time.Millisecond
		httpServer.Start()
		defer httpServer.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, httpServer.URL+"/api/matches/"+matchID+"/stream", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
		response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
		if err != nil {
			t.Fatalf("GET stream: %v", err)
		}
		defer response.Body.Close()
		reader := assertSSEConnected(t, response)
		call := <-calls
		if call.actorID != state.User.ID || call.matchID != targetID || !bytes.Equal(call.sessionID, state.Session.ID) {
			t.Errorf("SubscribeMatch call = actor %v session %v match %v", call.actorID, call.sessionID, call.matchID)
		}

		initialSnapshot := decodeMatchStreamSnapshot(t, readMatchStreamEvent(t, reader))
		if initialSnapshot.MatchID != targetID || initialSnapshot.State != matches.StateOpen ||
			initialSnapshot.Revision != 2 || initialSnapshot.Match == nil ||
			len(initialSnapshot.Match.OpenSlots) != 1 || initialSnapshot.Match.OpenSlots[0] != matches.SideB {
			t.Errorf("initial snapshot = %+v", initialSnapshot)
		}

		// Wait past both the request timeout and the write timeout before
		// publishing; the stream must still be alive and flush the event.
		time.Sleep(80 * time.Millisecond)
		updates <- testMatchStreamUpdate(t, targetID, matches.StatePending, 3, &matches.CompactMatch{
			Score:          &matches.Score{Final: []int{10, 7}},
			SubmittedBy:    &submittedBy,
			SubmittedAt:    &submittedAt,
			Participants:   []matches.CompactParticipant{{UserID: playerID, Name: "Ana", Side: matches.SideA}},
			OpenSlots:      []string{},
			HasOpenDispute: false,
			Events:         []matches.CompactEvent{{ID: eventID, Type: "score_submitted", ActorID: &submittedBy, CreatedAt: submittedAt}},
		})
		liveSnapshot := decodeMatchStreamSnapshot(t, readMatchStreamEvent(t, reader))
		if liveSnapshot.MatchID != targetID || liveSnapshot.State != matches.StatePending ||
			liveSnapshot.Revision != 3 || liveSnapshot.Match == nil ||
			liveSnapshot.Match.Score == nil || len(liveSnapshot.Match.Score.Final) != 2 ||
			liveSnapshot.Match.Score.Final[0] != 10 || liveSnapshot.Match.Score.Final[1] != 7 ||
			liveSnapshot.Match.SubmittedBy == nil || *liveSnapshot.Match.SubmittedBy != submittedBy ||
			len(liveSnapshot.Match.Events) != 1 || liveSnapshot.Match.Events[0].ID != eventID {
			t.Errorf("live snapshot = %+v", liveSnapshot)
		}

		updates <- testMatchStreamUpdate(t, targetID, matches.StatePending, 4, nil)
		fallbackData := readMatchStreamEvent(t, reader)
		var rawFallback map[string]json.RawMessage
		if err := json.Unmarshal(fallbackData, &rawFallback); err != nil {
			t.Fatalf("decode fallback snapshot: %v", err)
		}
		if string(rawFallback["match"]) != "null" {
			t.Errorf("fallback match = %s, want null", rawFallback["match"])
		}
		fallbackSnapshot := decodeMatchStreamSnapshot(t, fallbackData)
		if fallbackSnapshot.MatchID != targetID || fallbackSnapshot.State != matches.StatePending ||
			fallbackSnapshot.Revision != 4 || fallbackSnapshot.Match != nil {
			t.Errorf("fallback snapshot = %+v", fallbackSnapshot)
		}

		// Closing the subscription ends the stream and unsubscribes.
		close(updates)
		if _, err := reader.ReadString('\n'); !errors.Is(err, io.EOF) {
			t.Errorf("stream read after close error = %v, want EOF", err)
		}
		select {
		case <-unsubscribed:
		case <-time.After(time.Second):
			t.Error("unsubscribe was not called")
		}
	})

	t.Run("terminal snapshots are written then stream closes", func(t *testing.T) {
		for _, terminal := range []string{matches.StateValid, matches.StateVoided, matches.StateExpired} {
			t.Run(terminal, func(t *testing.T) {
				fake := &fakeMatchService{}
				updates := make(chan matches.StreamUpdate, 1)
				unsubscribed := make(chan struct{}, 1)
				initial := testMatchStreamUpdate(t, targetID, matches.StatePending, 5, &matches.CompactMatch{
					Participants: []matches.CompactParticipant{},
					OpenSlots:    []string{},
					Events:       []matches.CompactEvent{},
				})
				updates <- testMatchStreamUpdate(t, targetID, terminal, 6, nil)
				fake.subscribeMatch = func(_ context.Context, _ uuid.UUID, _ []byte, _ uuid.UUID) (matches.MatchStream, error) {
					return matches.MatchStream{
						Initial:     initial,
						Updates:     updates,
						Unsubscribe: func() { unsubscribed <- struct{}{} },
					}, nil
				}
				srv, _ := newMatchesTestServer(t, fake)
				httpServer := httptest.NewServer(srv.Handler())
				defer httpServer.Close()

				request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/api/matches/"+matchID+"/stream", nil)
				if err != nil {
					t.Fatalf("NewRequest: %v", err)
				}
				request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
				response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
				if err != nil {
					t.Fatalf("GET stream: %v", err)
				}
				defer response.Body.Close()
				reader := assertSSEConnected(t, response)

				initialSnapshot := decodeMatchStreamSnapshot(t, readMatchStreamEvent(t, reader))
				if initialSnapshot.State != matches.StatePending || initialSnapshot.Revision != 5 {
					t.Errorf("initial snapshot = %+v", initialSnapshot)
				}
				terminalSnapshot := decodeMatchStreamSnapshot(t, readMatchStreamEvent(t, reader))
				if terminalSnapshot.MatchID != targetID || terminalSnapshot.State != terminal ||
					terminalSnapshot.Revision != 6 || terminalSnapshot.Match != nil {
					t.Errorf("terminal snapshot = %+v", terminalSnapshot)
				}

				// The updates channel remains open; the handler must still end
				// the response after writing the terminal snapshot.
				if _, err := reader.ReadString('\n'); !errors.Is(err, io.EOF) {
					t.Errorf("stream read after terminal snapshot error = %v, want EOF", err)
				}
				select {
				case <-unsubscribed:
				case <-time.After(time.Second):
					t.Error("unsubscribe was not called")
				}
			})
		}
	})

	t.Run("subscription errors return JSON before streaming", func(t *testing.T) {
		cases := []struct {
			name   string
			err    error
			status int
			code   string
		}{
			{name: "not found", err: service.ErrNotFound, status: http.StatusNotFound, code: httpx.CodeNotFound},
			{name: "forbidden", err: service.ErrForbidden, status: http.StatusForbidden, code: httpx.CodeForbidden},
			{name: "non-live match", err: service.ErrConflict, status: http.StatusConflict, code: httpx.CodeConflict},
			{name: "broker unavailable", err: service.ErrUnavailable, status: http.StatusServiceUnavailable, code: httpx.CodeServiceUnavailable},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fake := &fakeMatchService{}
				var gotActor, gotMatch uuid.UUID
				var gotSession []byte
				fake.subscribeMatch = func(_ context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) (matches.MatchStream, error) {
					gotActor, gotMatch, gotSession = actorID, matchID, append([]byte(nil), sessionID...)
					return matches.MatchStream{}, tc.err
				}
				srv, state := newMatchesTestServer(t, fake)
				recorder := httptest.NewRecorder()
				srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/matches/"+matchID+"/stream", "raw-token", ""))
				if recorder.Code != tc.status {
					t.Errorf("status = %d, want %d; body=%s", recorder.Code, tc.status, recorder.Body.String())
				}
				if gotActor != state.User.ID || gotMatch != targetID || !bytes.Equal(gotSession, state.Session.ID) {
					t.Errorf("SubscribeMatch call = actor %v session %v match %v", gotActor, gotSession, gotMatch)
				}
				if got := recorder.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
					t.Errorf("error Content-Type = %q, want JSON", got)
				}
				if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != tc.code {
					t.Errorf("code = %q, want %q", envelope.Error.Code, tc.code)
				}
				if strings.Contains(recorder.Body.String(), "event: match_updated") {
					t.Error("error response unexpectedly streamed an event")
				}
			})
		}
	})

	t.Run("invalid match id is 404 before subscribe", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.subscribeMatch = func(context.Context, uuid.UUID, []byte, uuid.UUID) (matches.MatchStream, error) {
			t.Error("service called for invalid match id")
			return matches.MatchStream{}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/matches/bogus/stream", "raw-token", ""))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
		if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != httpx.CodeNotFound {
			t.Errorf("code = %q, want not_found", envelope.Error.Code)
		}
	})
}

func TestMatchStreamSkipsStaleAndDuplicateRevisions(t *testing.T) {
	matchID := uuid.MustParse("01900000-0000-7000-8000-000000000201")
	id := matchID.String()
	updates := make(chan matches.StreamUpdate, 5)
	initial := testMatchStreamUpdate(t, matchID, matches.StateOpen, 2, &matches.CompactMatch{
		Participants: []matches.CompactParticipant{},
		OpenSlots:    []string{matches.SideB},
		Events:       []matches.CompactEvent{},
	})
	updates <- testMatchStreamUpdate(t, matchID, matches.StateOpen, 3, nil)
	updates <- testMatchStreamUpdate(t, matchID, matches.StateOpen, 2, nil)
	updates <- testMatchStreamUpdate(t, matchID, matches.StatePending, 4, nil)
	updates <- testMatchStreamUpdate(t, matchID, matches.StatePending, 4, nil)
	updates <- testMatchStreamUpdate(t, matchID, matches.StatePending, 5, nil)
	close(updates)

	fake := &fakeMatchService{}
	fake.subscribeMatch = func(_ context.Context, _ uuid.UUID, _ []byte, _ uuid.UUID) (matches.MatchStream, error) {
		return matches.MatchStream{Initial: initial, Updates: updates, Unsubscribe: func() {}}, nil
	}
	srv, _ := newMatchesTestServer(t, fake)
	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/api/matches/"+id+"/stream", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
	response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("GET stream: %v", err)
	}
	defer response.Body.Close()
	reader := assertSSEConnected(t, response)
	if got := decodeMatchStreamSnapshot(t, readMatchStreamEvent(t, reader)); got.Revision != 2 {
		t.Fatalf("initial revision = %d, want 2", got.Revision)
	}
	for _, want := range []struct {
		state    string
		revision int64
	}{
		{matches.StateOpen, 3},
		{matches.StatePending, 4},
		{matches.StatePending, 5},
	} {
		got := decodeMatchStreamSnapshot(t, readMatchStreamEvent(t, reader))
		if got.State != want.state || got.Revision != want.revision {
			t.Errorf("stream snapshot = state %q revision %d, want %q %d", got.State, got.Revision, want.state, want.revision)
		}
	}
	if _, err := reader.ReadString('\n'); !errors.Is(err, io.EOF) {
		t.Errorf("stream read after updates error = %v, want EOF", err)
	}
}
