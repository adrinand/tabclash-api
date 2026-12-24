package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/config"
	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/auth"
	"github.com/adrinand/tabclash-api/internal/service/groups"
)

type fakeGroups struct {
	group       groups.Group
	invite      *groups.GroupInvite
	groups      []groups.GroupSummary
	members     []groups.GroupMember
	token       string
	roleResult  groups.MemberRole
	err         error
	createCalls []struct {
		actorID     uuid.UUID
		name        string
		description string
	}
	updateCalls []struct {
		userID  uuid.UUID
		groupID uuid.UUID
		input   groups.GroupUpdate
	}
	getCalls []struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}
	deleteCalls []struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}
	listMembersCalls []struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}
	changeRoleCalls []struct {
		userID   uuid.UUID
		groupID  uuid.UUID
		targetID uuid.UUID
		role     string
	}
	removeMemberCalls []struct {
		userID   uuid.UUID
		groupID  uuid.UUID
		targetID uuid.UUID
	}
	transferCalls []struct {
		userID   uuid.UUID
		groupID  uuid.UUID
		targetID uuid.UUID
	}
	createInviteCalls []struct {
		userID     uuid.UUID
		groupID    uuid.UUID
		regenerate bool
	}
	disableInviteCalls []struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}
	joinCalls []struct {
		userID uuid.UUID
		token  string
	}
}

func (f *fakeGroups) Create(_ context.Context, actorID uuid.UUID, name, description string) (groups.Group, error) {
	f.createCalls = append(f.createCalls, struct {
		actorID     uuid.UUID
		name        string
		description string
	}{actorID, name, description})
	if f.err != nil {
		return groups.Group{}, f.err
	}
	return f.group, nil
}

func (f *fakeGroups) List(_ context.Context, userID uuid.UUID) ([]groups.GroupSummary, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.groups, nil
}

func (f *fakeGroups) Get(_ context.Context, userID, groupID uuid.UUID) (groups.GroupDetail, error) {
	f.getCalls = append(f.getCalls, struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}{userID, groupID})
	if f.err != nil {
		return groups.GroupDetail{}, f.err
	}
	return groups.GroupDetail{Group: f.group, Invite: f.invite}, nil
}

func (f *fakeGroups) Update(_ context.Context, userID, groupID uuid.UUID, input groups.GroupUpdate) (groups.Group, error) {
	f.updateCalls = append(f.updateCalls, struct {
		userID  uuid.UUID
		groupID uuid.UUID
		input   groups.GroupUpdate
	}{userID, groupID, input})
	if f.err != nil {
		return groups.Group{}, f.err
	}
	return f.group, nil
}

func (f *fakeGroups) Delete(_ context.Context, userID, groupID uuid.UUID) error {
	f.deleteCalls = append(f.deleteCalls, struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}{userID, groupID})
	return f.err
}

func (f *fakeGroups) ListMembers(_ context.Context, userID, groupID uuid.UUID) ([]groups.GroupMember, error) {
	f.listMembersCalls = append(f.listMembersCalls, struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}{userID, groupID})
	if f.err != nil {
		return nil, f.err
	}
	return f.members, nil
}

func (f *fakeGroups) ChangeMemberRole(_ context.Context, userID, groupID, targetID uuid.UUID, role string) (groups.MemberRole, error) {
	f.changeRoleCalls = append(f.changeRoleCalls, struct {
		userID   uuid.UUID
		groupID  uuid.UUID
		targetID uuid.UUID
		role     string
	}{userID, groupID, targetID, role})
	if f.err != nil {
		return groups.MemberRole{}, f.err
	}
	return f.roleResult, nil
}

func (f *fakeGroups) RemoveMember(_ context.Context, userID, groupID, targetID uuid.UUID) error {
	f.removeMemberCalls = append(f.removeMemberCalls, struct {
		userID   uuid.UUID
		groupID  uuid.UUID
		targetID uuid.UUID
	}{userID, groupID, targetID})
	return f.err
}

func (f *fakeGroups) TransferOwnership(_ context.Context, userID, groupID, targetID uuid.UUID) error {
	f.transferCalls = append(f.transferCalls, struct {
		userID   uuid.UUID
		groupID  uuid.UUID
		targetID uuid.UUID
	}{userID, groupID, targetID})
	return f.err
}

func (f *fakeGroups) CreateInvite(_ context.Context, userID, groupID uuid.UUID, regenerate bool) (string, error) {
	f.createInviteCalls = append(f.createInviteCalls, struct {
		userID     uuid.UUID
		groupID    uuid.UUID
		regenerate bool
	}{userID, groupID, regenerate})
	if f.err != nil {
		return "", f.err
	}
	return f.token, nil
}

func (f *fakeGroups) DisableInvite(_ context.Context, userID, groupID uuid.UUID) error {
	f.disableInviteCalls = append(f.disableInviteCalls, struct {
		userID  uuid.UUID
		groupID uuid.UUID
	}{userID, groupID})
	return f.err
}

func (f *fakeGroups) Join(_ context.Context, userID uuid.UUID, token string) (groups.Group, error) {
	f.joinCalls = append(f.joinCalls, struct {
		userID uuid.UUID
		token  string
	}{userID, token})
	if f.err != nil {
		return groups.Group{}, f.err
	}
	return f.group, nil
}

func newGroupsTestServer(t *testing.T, groups GroupService) (*Server, auth.AuthState) {
	t.Helper()
	_, _, state := sampleAuthState()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := config.Config{
		Port:                   8080,
		Env:                    "test",
		LogLevel:               slog.LevelDebug,
		RequestTimeout:         time.Second,
		ShutdownTimeout:        time.Second,
		SessionTTL:             720 * time.Hour,
		SessionRefreshInterval: time.Hour,
	}
	srv := New(cfg, logger, &fakeAccounts{state: state}, nil, groups, nil, nil, nil)
	return srv, state
}

func groupJSONRequest(method, path, token, body string) *http.Request {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	req.Header.Set("Accept", "application/json")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

func sampleGroup() groups.Group {
	return groups.Group{
		ID:          uuid.MustParse("01900000-0000-7000-8000-000000000010"),
		Name:        "Demo Group",
		Description: "Night",
		Settings: groups.GroupSettings{
			Sports: map[string]groups.SportSettings{
				groups.SportFoosball: {Enabled: true, BestOf: groups.BestOf{Fixed: true, Value: 3}},
			},
			MatchCreation: groups.MatchCreationMembers,
			InvitePolicy:  groups.InvitePolicyAdmins,
		},
		Role: "owner",
	}
}

func decodeErrorEnvelope(t *testing.T, recorder *httptest.ResponseRecorder) httpx.ErrorResponse {
	t.Helper()
	var envelope httpx.ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response is not JSON: %v (body=%s)", err, recorder.Body.String())
	}
	return envelope
}

func TestGroupRoutesRequireAuth(t *testing.T) {
	routes := []struct {
		name   string
		method string
		path   string
	}{
		{name: "create", method: http.MethodPost, path: "/api/groups"},
		{name: "list", method: http.MethodGet, path: "/api/groups"},
		{name: "get", method: http.MethodGet, path: "/api/groups/01900000-0000-7000-8000-000000000010"},
		{name: "update", method: http.MethodPatch, path: "/api/groups/01900000-0000-7000-8000-000000000010"},
		{name: "delete", method: http.MethodDelete, path: "/api/groups/01900000-0000-7000-8000-000000000010"},
		{name: "create invite", method: http.MethodPost, path: "/api/groups/01900000-0000-7000-8000-000000000010/invites"},
		{name: "disable invite", method: http.MethodDelete, path: "/api/groups/01900000-0000-7000-8000-000000000010/invites"},
		{name: "join", method: http.MethodPost, path: "/api/invites/abc/join"},
		{name: "members", method: http.MethodGet, path: "/api/groups/01900000-0000-7000-8000-000000000010/members"},
		{name: "update member", method: http.MethodPatch, path: "/api/groups/01900000-0000-7000-8000-000000000010/members/01900000-0000-7000-8000-000000000002"},
		{name: "remove member", method: http.MethodDelete, path: "/api/groups/01900000-0000-7000-8000-000000000010/members/01900000-0000-7000-8000-000000000002"},
		{name: "transfer", method: http.MethodPost, path: "/api/groups/01900000-0000-7000-8000-000000000010/transfer"},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			srv, _ := newGroupsTestServer(t, &fakeGroups{})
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

func TestCreateGroupHandler(t *testing.T) {
	group := sampleGroup()
	fake := &fakeGroups{group: group}
	srv, state := newGroupsTestServer(t, fake)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups", "raw-token", `{"name":"Demo Group","description":"Night"}`))

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
	}
	if len(fake.createCalls) != 1 || fake.createCalls[0].actorID != state.User.ID ||
		fake.createCalls[0].name != "Demo Group" || fake.createCalls[0].description != "Night" {
		t.Errorf("create calls = %+v", fake.createCalls)
	}
	var got groups.Group
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if got.ID != group.ID || got.Name != group.Name || got.Role != "owner" ||
		got.Settings.Sports["foosball"].BestOf != (groups.BestOf{Fixed: true, Value: 3}) {
		t.Errorf("response = %+v", got)
	}

	// Unknown field is rejected before the service is called.
	recorder = httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups", "raw-token", `{"name":"Demo","bogus":true}`))
	if recorder.Code != http.StatusBadRequest {
		t.Errorf("unknown field status = %d, want 400", recorder.Code)
	}
	if len(fake.createCalls) != 1 {
		t.Errorf("service called for invalid body: %+v", fake.createCalls)
	}
}

func TestListGroupsHandler(t *testing.T) {
	fake := &fakeGroups{groups: []groups.GroupSummary{{ID: uuid.New(), Name: "Demo", Description: "", Role: "member"}}}
	srv, _ := newGroupsTestServer(t, fake)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/groups", "raw-token", ""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Groups []groups.GroupSummary `json:"groups"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Groups) != 1 || body.Groups[0].Role != "member" {
		t.Errorf("groups = %+v", body.Groups)
	}
}

func TestGetAndUpdateGroupErrors(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"

	t.Run("invalid id is 404", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/groups/not-a-uuid", "raw-token", ""))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
		if len(fake.getCalls) != 0 {
			t.Error("service called for invalid id")
		}
	})

	t.Run("non-member not found", func(t *testing.T) {
		srv, _ := newGroupsTestServer(t, &fakeGroups{err: service.ErrNotFound})
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/groups/"+groupID, "raw-token", ""))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
		if envelope := decodeErrorEnvelope(t, recorder); envelope.Error.Code != httpx.CodeNotFound {
			t.Errorf("code = %q, want not_found", envelope.Error.Code)
		}
	})

	t.Run("member without role is forbidden", func(t *testing.T) {
		srv, _ := newGroupsTestServer(t, &fakeGroups{err: service.ErrForbidden})
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/groups/"+groupID, "raw-token", `{"name":"X"}`))
		if recorder.Code != http.StatusForbidden {
			t.Errorf("status = %d, want 403", recorder.Code)
		}
	})

	t.Run("get returns invite state for admins", func(t *testing.T) {
		fake := &fakeGroups{
			group:  sampleGroup(),
			invite: &groups.GroupInvite{Active: true, Token: "tok-1"},
		}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/groups/"+groupID, "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var got struct {
			ID     string              `json:"id"`
			Role   string              `json:"role"`
			Invite *groups.GroupInvite `json:"invite"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.ID != groupID || got.Role != "owner" || got.Invite == nil ||
			!got.Invite.Active || got.Invite.Token != "tok-1" {
			t.Errorf("GET response = %+v", got)
		}
	})

	t.Run("get with no invite returns null invite", func(t *testing.T) {
		fake := &fakeGroups{group: sampleGroup()}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/groups/"+groupID, "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), `"invite":null`) {
			t.Errorf("GET body = %s, want null invite field", recorder.Body.String())
		}
	})

	t.Run("patch passes partial update", func(t *testing.T) {
		group := sampleGroup()
		fake := &fakeGroups{group: group}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/groups/"+groupID, "raw-token",
			`{"settings":{"sports":{"foosball":{"best_of":7}},"invite_policy":"members"}}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if len(fake.updateCalls) != 1 {
			t.Fatalf("update calls = %+v", fake.updateCalls)
		}
		call := fake.updateCalls[0]
		if call.groupID.String() != groupID || call.input.Name != nil || call.input.Description != nil || call.input.Settings == nil {
			t.Fatalf("update input = %+v", call.input)
		}
		if call.input.Settings.MatchCreation != nil {
			t.Error("omitted match_creation was not nil")
		}
		foosball, ok := call.input.Settings.Sports["foosball"]
		if !ok || foosball.BestOf == nil || *foosball.BestOf != (groups.BestOf{Fixed: true, Value: 7}) {
			t.Errorf("sports patch = %+v", call.input.Settings.Sports)
		}
		if foosball.Enabled != nil {
			t.Errorf("enabled patch = %v, want nil", *foosball.Enabled)
		}
		if call.input.Settings.InvitePolicy == nil || *call.input.Settings.InvitePolicy != "members" {
			t.Errorf("invite_policy patch = %+v", call.input.Settings.InvitePolicy)
		}
	})

	t.Run("patch accepts any best_of and enabled", func(t *testing.T) {
		fake := &fakeGroups{group: sampleGroup()}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/groups/"+groupID, "raw-token",
			`{"settings":{"sports":{"foosball":{"best_of":"any"},"table_tennis":{"enabled":false}}}}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		sports := fake.updateCalls[0].input.Settings.Sports
		foosball := sports["foosball"]
		if foosball.BestOf == nil || *foosball.BestOf != (groups.BestOf{}) {
			t.Errorf("foosball best_of patch = %+v, want any", foosball.BestOf)
		}
		tableTennis, ok := sports["table_tennis"]
		if !ok || tableTennis.Enabled == nil || *tableTennis.Enabled {
			t.Errorf("table tennis patch = %+v, want enabled=false", tableTennis)
		}
	})

	t.Run("patch rejects unknown sport settings and old shape", func(t *testing.T) {
		bodies := []string{
			`{"settings":{"sports":{"foosball":{"bogus":1}}}}`,
			`{"settings":{"best_of":{"foosball":7}}}`,
		}
		for _, body := range bodies {
			fake := &fakeGroups{group: sampleGroup()}
			srv, _ := newGroupsTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/groups/"+groupID, "raw-token", body))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("body %s: status = %d, want 400", body, recorder.Code)
			}
			if len(fake.updateCalls) != 0 {
				t.Errorf("body %s: update calls = %+v, want none", body, fake.updateCalls)
			}
		}
	})

	t.Run("empty patch reaches service", func(t *testing.T) {
		fake := &fakeGroups{group: sampleGroup()}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/groups/"+groupID, "raw-token", `{}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", recorder.Code)
		}
		call := fake.updateCalls[0]
		if call.input.Name != nil || call.input.Description != nil || call.input.Settings != nil {
			t.Errorf("empty patch filled fields: %+v", call.input)
		}
	})
}

func TestDeleteAndTransferHandlers(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"
	targetID := "01900000-0000-7000-8000-000000000002"

	t.Run("delete group returns 204", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, state := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodDelete, "/api/groups/"+groupID, "raw-token", ""))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", recorder.Code)
		}
		if len(fake.deleteCalls) != 1 || fake.deleteCalls[0].userID != state.User.ID || fake.deleteCalls[0].groupID.String() != groupID {
			t.Errorf("delete calls = %+v", fake.deleteCalls)
		}
	})

	t.Run("transfer parses user_id", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, state := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/"+groupID+"/transfer", "raw-token", `{"user_id":"`+targetID+`"}`))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204; body=%s", recorder.Code, recorder.Body.String())
		}
		if len(fake.transferCalls) != 1 || fake.transferCalls[0].userID != state.User.ID ||
			fake.transferCalls[0].groupID.String() != groupID || fake.transferCalls[0].targetID.String() != targetID {
			t.Errorf("transfer calls = %+v", fake.transferCalls)
		}
	})

	t.Run("transfer rejects invalid user_id", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, _ := newGroupsTestServer(t, fake)
		for _, body := range []string{`{}`, `{"user_id":"nope"}`, `{"user_id":"00000000-0000-0000-0000-000000000000"}`} {
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/"+groupID+"/transfer", "raw-token", body))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("body %s status = %d, want 400", body, recorder.Code)
			}
		}
		if len(fake.transferCalls) != 0 {
			t.Error("service called for invalid user_id")
		}
	})
}

func TestMemberHandlers(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"
	targetID := "01900000-0000-7000-8000-000000000002"

	t.Run("list members wraps in members key", func(t *testing.T) {
		fake := &fakeGroups{members: []groups.GroupMember{{UserID: uuid.MustParse(targetID), Name: "Ben", Role: "admin", JoinedAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}}}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodGet, "/api/groups/"+groupID+"/members", "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var body struct {
			Members []groups.GroupMember `json:"members"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(body.Members) != 1 || body.Members[0].Role != "admin" || body.Members[0].Name != "Ben" {
			t.Errorf("members = %+v", body.Members)
		}
	})

	t.Run("update member role", func(t *testing.T) {
		fake := &fakeGroups{roleResult: groups.MemberRole{UserID: uuid.MustParse(targetID), Role: "admin"}}
		srv, state := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/groups/"+groupID+"/members/"+targetID, "raw-token", `{"role":"admin"}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if len(fake.changeRoleCalls) != 1 || fake.changeRoleCalls[0].userID != state.User.ID ||
			fake.changeRoleCalls[0].targetID.String() != targetID || fake.changeRoleCalls[0].role != "admin" {
			t.Errorf("change role calls = %+v", fake.changeRoleCalls)
		}
		var got groups.MemberRole
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.UserID.String() != targetID || got.Role != "admin" {
			t.Errorf("response = %+v", got)
		}
	})

	t.Run("invalid target uuid is 404", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, _ := newGroupsTestServer(t, fake)
		for _, method := range []string{http.MethodPatch, http.MethodDelete} {
			recorder := httptest.NewRecorder()
			body := ""
			if method == http.MethodPatch {
				body = `{"role":"admin"}`
			}
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(method, "/api/groups/"+groupID+"/members/bogus", "raw-token", body))
			if recorder.Code != http.StatusNotFound {
				t.Errorf("%s status = %d, want 404", method, recorder.Code)
			}
		}
		if len(fake.changeRoleCalls) != 0 || len(fake.removeMemberCalls) != 0 {
			t.Error("service called for invalid target uuid")
		}
	})

	t.Run("remove member returns 204", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, state := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodDelete, "/api/groups/"+groupID+"/members/"+targetID, "raw-token", ""))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", recorder.Code)
		}
		if len(fake.removeMemberCalls) != 1 || fake.removeMemberCalls[0].userID != state.User.ID ||
			fake.removeMemberCalls[0].targetID.String() != targetID {
			t.Errorf("remove calls = %+v", fake.removeMemberCalls)
		}
	})

	t.Run("leave group targets the caller", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, state := newGroupsTestServer(t, fake)
		selfID := state.User.ID.String()
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodDelete, "/api/groups/"+groupID+"/members/"+selfID, "raw-token", ""))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", recorder.Code)
		}
		if len(fake.removeMemberCalls) != 1 || fake.removeMemberCalls[0].userID != state.User.ID ||
			fake.removeMemberCalls[0].targetID != state.User.ID {
			t.Errorf("leave calls = %+v", fake.removeMemberCalls)
		}
	})
}

func TestInviteHandlers(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"

	t.Run("create with no body returns token", func(t *testing.T) {
		fake := &fakeGroups{token: "tok-1"}
		srv, state := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/"+groupID+"/invites", "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if len(fake.createInviteCalls) != 1 || fake.createInviteCalls[0].userID != state.User.ID ||
			fake.createInviteCalls[0].regenerate {
			t.Errorf("create invite calls = %+v", fake.createInviteCalls)
		}
		var got struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.Token != "tok-1" {
			t.Errorf("token = %q, want tok-1", got.Token)
		}
	})

	t.Run("create requires JSON request", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, _ := newGroupsTestServer(t, fake)
		req := httptest.NewRequest(http.MethodPost, "/api/groups/"+groupID+"/invites", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", recorder.Code)
		}
		if len(fake.createInviteCalls) != 0 {
			t.Errorf("service called without JSON request: %+v", fake.createInviteCalls)
		}
	})

	t.Run("regenerate flag is passed", func(t *testing.T) {
		fake := &fakeGroups{token: "tok-2"}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/"+groupID+"/invites", "raw-token", `{"regenerate":true}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if len(fake.createInviteCalls) != 1 || !fake.createInviteCalls[0].regenerate {
			t.Errorf("create invite calls = %+v", fake.createInviteCalls)
		}
	})

	t.Run("unknown invite body field rejected", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, _ := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/groups/"+groupID+"/invites", "raw-token", `{"bogus":true}`))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400", recorder.Code)
		}
		if len(fake.createInviteCalls) != 0 {
			t.Error("service called for invalid body")
		}
	})

	t.Run("disable invite returns 204", func(t *testing.T) {
		fake := &fakeGroups{}
		srv, state := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodDelete, "/api/groups/"+groupID+"/invites", "raw-token", ""))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", recorder.Code)
		}
		if len(fake.disableInviteCalls) != 1 || fake.disableInviteCalls[0].userID != state.User.ID {
			t.Errorf("disable invite calls = %+v", fake.disableInviteCalls)
		}
	})

	t.Run("join returns group with role", func(t *testing.T) {
		group := sampleGroup()
		group.Role = "member"
		fake := &fakeGroups{group: group}
		srv, state := newGroupsTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/invites/invite-token/join", "raw-token", ""))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if len(fake.joinCalls) != 1 || fake.joinCalls[0].userID != state.User.ID || fake.joinCalls[0].token != "invite-token" {
			t.Errorf("join calls = %+v", fake.joinCalls)
		}
		var got groups.Group
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.ID != group.ID || got.Role != "member" {
			t.Errorf("response = %+v", got)
		}
	})

	t.Run("join unknown token is 404", func(t *testing.T) {
		srv, _ := newGroupsTestServer(t, &fakeGroups{err: service.ErrNotFound})
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/invites/missing/join", "raw-token", ""))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", recorder.Code)
		}
	})
}
