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
	createGroup    func(ctx context.Context, actorID, groupID uuid.UUID, input matches.CreateInput) (matches.MatchDetail, error)
	listGroup      func(ctx context.Context, actorID, groupID uuid.UUID, params matches.ListParams) (matches.MatchPage, error)
	listMy         func(ctx context.Context, actorID uuid.UUID, params matches.ListParams) (matches.MatchPage, error)
	get            func(ctx context.Context, actorID, matchID uuid.UUID) (matches.MatchDetail, error)
	share          func(ctx context.Context, actorID, matchID uuid.UUID, regenerate bool) (matches.ShareResponse, error)
	preview        func(ctx context.Context, token string) (matches.Preview, error)
	join           func(ctx context.Context, actorID uuid.UUID, token, side string) (matches.MatchDetail, error)
	submitResult   func(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResultInput) (matches.ResultResponse, error)
	confirm        func(ctx context.Context, actorID, matchID uuid.UUID) (matches.ResultResponse, error)
	dispute        func(ctx context.Context, actorID, matchID uuid.UUID, input matches.DisputeInput) (matches.DisputeResponse, error)
	resolve        func(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResolveInput) (matches.ResultResponse, error)
	edit           func(ctx context.Context, actorID, matchID uuid.UUID, input matches.EditInput) (matches.MatchDetail, error)
	subscribeMatch func(ctx context.Context, actorID, matchID uuid.UUID) (<-chan matches.Update, func(), error)
	subscribeShare func(ctx context.Context, token string) (<-chan matches.Update, func(), error)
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

func (f *fakeMatchService) Share(ctx context.Context, actorID, matchID uuid.UUID, regenerate bool) (matches.ShareResponse, error) {
	if f.share == nil {
		return matches.ShareResponse{}, nil
	}
	return f.share(ctx, actorID, matchID, regenerate)
}

func (f *fakeMatchService) Preview(ctx context.Context, token string) (matches.Preview, error) {
	if f.preview == nil {
		return matches.Preview{}, nil
	}
	return f.preview(ctx, token)
}

func (f *fakeMatchService) Join(ctx context.Context, actorID uuid.UUID, token, side string) (matches.MatchDetail, error) {
	if f.join == nil {
		return matches.MatchDetail{}, nil
	}
	return f.join(ctx, actorID, token, side)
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

func (f *fakeMatchService) SubscribeMatch(ctx context.Context, actorID, matchID uuid.UUID) (<-chan matches.Update, func(), error) {
	if f.subscribeMatch == nil {
		ch := make(chan matches.Update)
		close(ch)
		return ch, func() {}, nil
	}
	return f.subscribeMatch(ctx, actorID, matchID)
}

func (f *fakeMatchService) SubscribeShare(ctx context.Context, token string) (<-chan matches.Update, func(), error) {
	if f.subscribeShare == nil {
		ch := make(chan matches.Update)
		close(ch)
		return ch, func() {}, nil
	}
	return f.subscribeShare(ctx, token)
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
		{name: "share match", method: http.MethodPost, path: "/api/matches/" + matchID + "/share"},
		{name: "join match", method: http.MethodPost, path: "/api/matches/share/token-1/join"},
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
	detail := matches.MatchDetail{
		Match: matches.Match{
			ID:         uuid.MustParse("01900000-0000-7000-8000-000000000201"),
			GroupID:    uuid.MustParse(groupID),
			CreatedBy:  uuid.MustParse("01900000-0000-7000-8000-000000000001"),
			Sport:      matches.SportFoosball,
			Format:     matches.FormatSingles,
			State:      matches.StateOpen,
			BestOf:     3,
			OpenSlots:  []string{matches.SideB},
			ShareToken: "share-1",
		},
		Share:  matches.Share{Token: "share-1", URL: "https://tabclash.party/m/share-1"},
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
		if body.ID != detail.ID || body.Share.URL != detail.Share.URL || len(body.OpenSlots) != 1 {
			t.Errorf("response = %+v", body)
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

func TestGetAndShareMatchHandlers(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"

	t.Run("get match returns detail", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotActor, gotMatch uuid.UUID
		fake.get = func(_ context.Context, actorID, targetMatchID uuid.UUID) (matches.MatchDetail, error) {
			gotActor, gotMatch = actorID, targetMatchID
			return matches.MatchDetail{
				Match:  matches.Match{ID: targetMatchID, State: matches.StateOpen, OpenSlots: []string{matches.SideB}},
				Share:  matches.Share{Token: "share-1", URL: "https://tabclash.party/m/share-1"},
				Events: []matches.Event{{ID: uuid.New(), Type: "created", Data: json.RawMessage(`{}`)}},
			}, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/matches/"+matchID, "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotMatch.String() != matchID {
			t.Errorf("call = actor %v match %v", gotActor, gotMatch)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if _, ok := raw["share"]; !ok {
			t.Error("detail response missing share")
		}
		if _, ok := raw["events"]; !ok {
			t.Error("detail response missing events")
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

	t.Run("share with empty body keeps token", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotRegenerate bool
		fake.share = func(_ context.Context, actorID, targetMatchID uuid.UUID, regenerate bool) (matches.ShareResponse, error) {
			gotRegenerate = regenerate
			return matches.ShareResponse{Token: "share-1", URL: "https://tabclash.party/m/share-1", OpenSlots: []string{matches.SideB}}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/share", "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotRegenerate {
			t.Error("regenerate = true for empty body")
		}
		var body matches.ShareResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if body.Token != "share-1" || body.URL != "https://tabclash.party/m/share-1" || len(body.OpenSlots) != 1 {
			t.Errorf("response = %+v", body)
		}
	})

	t.Run("share regenerate flag and unknown field", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotRegenerate bool
		fake.share = func(_ context.Context, _ uuid.UUID, _ uuid.UUID, regenerate bool) (matches.ShareResponse, error) {
			gotRegenerate = regenerate
			return matches.ShareResponse{Token: "share-2", URL: "https://tabclash.party/m/share-2", OpenSlots: []string{}}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/share", "raw-token", `{"regenerate":true}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", recorder.Code)
		}
		if !gotRegenerate {
			t.Error("regenerate flag not passed")
		}
		recorder = httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/share", "raw-token", `{"bogus":true}`))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("unknown field status = %d, want 400", recorder.Code)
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

func TestPreviewAndJoinMatchHandlers(t *testing.T) {
	t.Run("preview is public", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotToken string
		fake.preview = func(_ context.Context, token string) (matches.Preview, error) {
			gotToken = token
			return matches.Preview{
				Sport:        matches.SportFoosball,
				Format:       matches.FormatSingles,
				BestOf:       1,
				State:        matches.StateOpen,
				Group:        nil,
				Participants: []matches.PreviewParticipant{{UserID: uuid.New(), Name: "Ana", Side: matches.SideA}},
				OpenSlots:    []string{matches.SideB},
			}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/matches/share/token-1", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotToken != "token-1" {
			t.Errorf("token = %q, want token-1", gotToken)
		}
		var body matches.Preview
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if body.Group != nil || len(body.Participants) != 1 || len(body.OpenSlots) != 1 {
			t.Errorf("response = %+v", body)
		}
	})

	t.Run("preview unknown token is 404", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.preview = func(context.Context, string) (matches.Preview, error) {
			return matches.Preview{}, service.ErrNotFound
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/matches/share/missing", nil))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})

	t.Run("join passes side and returns detail", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotToken, gotSide string
		var gotActor uuid.UUID
		fake.join = func(_ context.Context, actorID uuid.UUID, token, side string) (matches.MatchDetail, error) {
			gotActor, gotToken, gotSide = actorID, token, side
			return matches.MatchDetail{Match: matches.Match{ID: uuid.New(), State: matches.StateOpen, OpenSlots: []string{}}, Events: []matches.Event{}}, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/share/token-1/join", "raw-token", `{"side":"B"}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotToken != "token-1" || gotSide != "B" {
			t.Errorf("call = actor %v token %q side %q", gotActor, gotToken, gotSide)
		}
	})

	t.Run("join error and body validation", func(t *testing.T) {
		cases := []struct {
			name   string
			body   string
			err    error
			status int
		}{
			{name: "missing side validation", body: `{}`, err: service.ErrValidation, status: http.StatusBadRequest},
			{name: "non-member forbidden", body: `{"side":"B"}`, err: service.ErrForbidden, status: http.StatusForbidden},
			{name: "full conflict", body: `{"side":"A"}`, err: service.ErrConflict, status: http.StatusConflict},
			{name: "unknown token", body: `{"side":"B"}`, err: service.ErrNotFound, status: http.StatusNotFound},
			{name: "unknown field", body: `{"side":"B","bogus":1}`, status: http.StatusBadRequest},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fake := &fakeMatchService{}
				fake.join = func(context.Context, uuid.UUID, string, string) (matches.MatchDetail, error) {
					if tc.err == nil {
						t.Error("service called for invalid body")
					}
					return matches.MatchDetail{}, tc.err
				}
				srv, _ := newMatchesTestServer(t, fake)
				recorder := httptest.NewRecorder()
				srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/share/token-1/join", "raw-token", tc.body))
				if recorder.Code != tc.status {
					t.Errorf("status = %d, want %d; body=%s", recorder.Code, tc.status, recorder.Body.String())
				}
			})
		}
	})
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
	if got := response.Header.Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}
	if got := response.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", got)
	}
	reader := bufio.NewReader(response.Body)
	readSSELine(t, reader, "retry: 3000\n")
	readSSELine(t, reader, "\n")
	readSSELine(t, reader, ": connected\n")
	readSSELine(t, reader, "\n")
	return reader
}

func TestMatchStreamHandlers(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"
	targetID := uuid.MustParse(matchID)

	t.Run("authenticated stream stays open past request and write timeouts", func(t *testing.T) {
		fake := &fakeMatchService{}
		updates := make(chan matches.Update, 1)
		unsubscribed := make(chan struct{}, 1)
		type subscribeCall struct {
			actorID uuid.UUID
			matchID uuid.UUID
		}
		calls := make(chan subscribeCall, 1)
		fake.subscribeMatch = func(_ context.Context, actorID, matchID uuid.UUID) (<-chan matches.Update, func(), error) {
			calls <- subscribeCall{actorID: actorID, matchID: matchID}
			return updates, func() { unsubscribed <- struct{}{} }, nil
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
		response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
		if err != nil {
			t.Fatalf("GET stream: %v", err)
		}
		defer response.Body.Close()
		reader := assertSSEConnected(t, response)
		call := <-calls
		if call.actorID != state.User.ID || call.matchID != targetID {
			t.Errorf("SubscribeMatch called with actor %v match %v", call.actorID, call.matchID)
		}

		// Wait past both the request timeout and the write timeout before
		// publishing; the stream must still be alive and flush the event.
		time.Sleep(80 * time.Millisecond)
		updates <- matches.Update{MatchID: targetID, State: matches.StateOpen}
		readSSELine(t, reader, "event: match_updated\n")
		dataLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read data line: %v", err)
		}
		if len(dataLine) < len("data: \n") || dataLine[:len("data: ")] != "data: " {
			t.Fatalf("data line = %q", dataLine)
		}
		var update matches.Update
		if err := json.Unmarshal([]byte(dataLine[len("data: "):]), &update); err != nil {
			t.Fatalf("decode update: %v (line=%q)", err, dataLine)
		}
		if update.MatchID != targetID || update.State != matches.StateOpen {
			t.Errorf("update = %+v", update)
		}
		readSSELine(t, reader, "\n")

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

	t.Run("public preview stream requires no session", func(t *testing.T) {
		fake := &fakeMatchService{}
		updates := make(chan matches.Update, 1)
		unsubscribed := make(chan struct{}, 1)
		tokens := make(chan string, 1)
		fake.subscribeShare = func(_ context.Context, token string) (<-chan matches.Update, func(), error) {
			tokens <- token
			return updates, func() { unsubscribed <- struct{}{} }, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		httpServer := httptest.NewServer(srv.Handler())
		defer httpServer.Close()

		response, err := http.Get(httpServer.URL + "/api/matches/share/share-token-1/stream")
		if err != nil {
			t.Fatalf("GET public stream: %v", err)
		}
		defer response.Body.Close()
		reader := assertSSEConnected(t, response)
		if gotToken := <-tokens; gotToken != "share-token-1" {
			t.Errorf("SubscribeShare token = %q, want share-token-1", gotToken)
		}
		updates <- matches.Update{MatchID: targetID, State: matches.StatePending, Status: matches.UpdateStatusScoreSubmitted}
		readSSELine(t, reader, "event: match_updated\n")
		readSSELine(t, reader, `data: {"match_id":"`+matchID+`","state":"pending","status":"score_submitted"}`+"\n")
		readSSELine(t, reader, "\n")
		close(updates)
		if _, err := reader.ReadString('\n'); !errors.Is(err, io.EOF) {
			t.Errorf("public stream read after close error = %v, want EOF", err)
		}
		select {
		case <-unsubscribed:
		case <-time.After(time.Second):
			t.Error("public unsubscribe was not called")
		}
	})

	t.Run("subscription errors return JSON before streaming", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.subscribeMatch = func(context.Context, uuid.UUID, uuid.UUID) (<-chan matches.Update, func(), error) {
			return nil, nil, service.ErrNotFound
		}
		fake.subscribeShare = func(context.Context, string) (<-chan matches.Update, func(), error) {
			return nil, nil, service.ErrConflict
		}
		srv, _ := newMatchesTestServer(t, fake)

		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/matches/"+matchID+"/stream", "raw-token", ""))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("authenticated stream not found status = %d, want 404", recorder.Code)
		}
		if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != httpx.CodeNotFound {
			t.Errorf("authenticated stream code = %q, want not_found", envelope.Error.Code)
		}
		if got := recorder.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Errorf("error Content-Type = %q, want JSON", got)
		}

		recorder = httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/matches/share/missing/stream", nil))
		if recorder.Code != http.StatusConflict {
			t.Errorf("closed match stream status = %d, want 409", recorder.Code)
		}
		if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != httpx.CodeConflict {
			t.Errorf("closed match stream code = %q, want conflict", envelope.Error.Code)
		}
	})
}
