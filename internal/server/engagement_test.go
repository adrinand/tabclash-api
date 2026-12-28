package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/engagement"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/ratings"
)

type fakeRatingsService struct {
	board   ratings.Leaderboard
	err     error
	actorID uuid.UUID
	groupID uuid.UUID
	sport   string
	format  string
	calls   int
}

func (f *fakeRatingsService) Leaderboard(_ context.Context, actorID, groupID uuid.UUID, sport, format string) (ratings.Leaderboard, error) {
	f.calls++
	f.actorID, f.groupID, f.sport, f.format = actorID, groupID, sport, format
	return f.board, f.err
}

type fakeEngagementService struct {
	xp            engagement.Progress
	achievements  engagement.AchievementList
	streak        engagement.Streak
	recap         engagement.Recap
	rivalries     engagement.Rivalries
	profile       engagement.Profile
	notifications []engagement.Notification
	err           error

	calls        []string
	actorID      uuid.UUID
	targetID     uuid.UUID
	groupID      uuid.UUID
	sport        string
	format       string
	week         string
	limit        int
	notification uuid.UUID
}

func (f *fakeEngagementService) XP(_ context.Context, userID uuid.UUID) (engagement.Progress, error) {
	f.calls = append(f.calls, "xp")
	f.actorID = userID
	return f.xp, f.err
}

func (f *fakeEngagementService) Achievements(_ context.Context, userID uuid.UUID) (engagement.AchievementList, error) {
	f.calls = append(f.calls, "achievements")
	f.actorID = userID
	return f.achievements, f.err
}

func (f *fakeEngagementService) Streak(_ context.Context, userID uuid.UUID) (engagement.Streak, error) {
	f.calls = append(f.calls, "streak")
	f.actorID = userID
	return f.streak, f.err
}

func (f *fakeEngagementService) Recap(_ context.Context, userID uuid.UUID, weekOf string) (engagement.Recap, error) {
	f.calls = append(f.calls, "recap")
	f.actorID, f.week = userID, weekOf
	return f.recap, f.err
}

func (f *fakeEngagementService) Rivalries(_ context.Context, actorID, groupID uuid.UUID, sport, format string) (engagement.Rivalries, error) {
	f.calls = append(f.calls, "rivalries")
	f.actorID, f.groupID, f.sport, f.format = actorID, groupID, sport, format
	return f.rivalries, f.err
}

func (f *fakeEngagementService) Profile(_ context.Context, viewerID, targetID uuid.UUID) (engagement.Profile, error) {
	f.calls = append(f.calls, "profile")
	f.actorID, f.targetID = viewerID, targetID
	return f.profile, f.err
}

func (f *fakeEngagementService) ListNotifications(_ context.Context, userID uuid.UUID, limit int) (engagement.NotificationList, error) {
	f.calls = append(f.calls, "notifications")
	f.actorID, f.limit = userID, limit
	unread := 0
	for _, notification := range f.notifications {
		if notification.ReadAt == nil {
			unread++
		}
	}
	return engagement.NotificationList{Notifications: f.notifications, UnreadCount: unread}, f.err
}

func (f *fakeEngagementService) MarkNotificationRead(_ context.Context, userID, notificationID uuid.UUID) error {
	f.calls = append(f.calls, "read")
	f.actorID, f.notification = userID, notificationID
	return f.err
}

func newEngagementTestServer(t *testing.T, ratingsService RatingsService, engagementService EngagementService) (*Server, authStateForTest) {
	t.Helper()
	srv, state := newMatchesTestServerWithServices(t, &fakeMatchService{}, ratingsService, engagementService, time.Second)
	return srv, authStateForTest{userID: state.User.ID}
}

type authStateForTest struct {
	userID uuid.UUID
}

func TestNewMatchActionHandlers(t *testing.T) {
	matchID := "01900000-0000-7000-8000-000000000201"
	targetID := uuid.MustParse(matchID)

	t.Run("confirm", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotActor, gotMatch uuid.UUID
		fake.confirm = func(_ context.Context, actorID, matchID uuid.UUID) (matches.ResultResponse, error) {
			gotActor, gotMatch = actorID, matchID
			return matches.ResultResponse{Match: matches.ResultMatch{ID: matchID, State: matches.StateValid}}, nil
		}
		srv, state := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/matches/"+matchID+"/confirm", "raw-token", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotActor != state.User.ID || gotMatch != targetID {
			t.Errorf("confirm call = %v %v", gotActor, gotMatch)
		}
		var body matches.ResultResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if body.Match.ID != targetID || body.Match.State != matches.StateValid || body.Preview != nil {
			t.Errorf("response = %+v", body)
		}
	})

	t.Run("dispute accepts empty and reasoned bodies", func(t *testing.T) {
		fake := &fakeMatchService{}
		var reasons []string
		fake.dispute = func(_ context.Context, _ uuid.UUID, _ uuid.UUID, input matches.DisputeInput) (matches.DisputeResponse, error) {
			reasons = append(reasons, input.Reason)
			return matches.DisputeResponse{
				Match: matches.ResultMatch{ID: targetID, State: matches.StatePending},
				Dispute: matches.Dispute{
					ID: uuid.New(), MatchID: targetID, OpenedBy: uuid.New(), Reason: input.Reason, Status: matches.DisputeStatusOpen,
				},
			}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)

		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/matches/"+matchID+"/dispute", "raw-token", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("empty dispute status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		req := authenticatedRequest(http.MethodPost, "/api/matches/"+matchID+"/dispute", "raw-token", bytes.NewBufferString(`{"reason":"wrong score"}`))
		req.Header.Set("Content-Type", "application/json")
		recorder = httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatalf("reasoned dispute status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if len(reasons) != 2 || reasons[0] != "" || reasons[1] != "wrong score" {
			t.Errorf("dispute reasons = %q", reasons)
		}
		var body matches.DisputeResponse
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Dispute.Reason != "wrong score" {
			t.Errorf("dispute response = %+v, %v", body, err)
		}
	})

	t.Run("dispute rejects unknown fields and missing JSON header", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.dispute = func(context.Context, uuid.UUID, uuid.UUID, matches.DisputeInput) (matches.DisputeResponse, error) {
			t.Error("service called for invalid dispute request")
			return matches.DisputeResponse{}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		req := authenticatedRequest(http.MethodPost, "/api/matches/"+matchID+"/dispute", "raw-token", bytes.NewBufferString(`{"bogus":true}`))
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, req)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("unknown field status = %d, want 400", recorder.Code)
		}
		raw := httptest.NewRequest(http.MethodPost, "/api/matches/"+matchID+"/dispute", nil)
		raw.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
		recorder = httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, raw)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("missing JSON header status = %d, want 400", recorder.Code)
		}
	})

	t.Run("resolve passes resolution", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotResolution string
		fake.resolve = func(_ context.Context, _ uuid.UUID, _ uuid.UUID, input matches.ResolveInput) (matches.ResultResponse, error) {
			gotResolution = input.Resolution
			return matches.ResultResponse{Match: matches.ResultMatch{ID: targetID, State: matches.StateVoided}}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/resolve", "raw-token", `{"resolution":"voided"}`))
		if recorder.Code != http.StatusOK || gotResolution != "voided" {
			t.Fatalf("resolve status=%d resolution=%q body=%s", recorder.Code, gotResolution, recorder.Body.String())
		}
	})

	t.Run("edit passes score and state", func(t *testing.T) {
		fake := &fakeMatchService{}
		var gotInput matches.EditInput
		fake.edit = func(_ context.Context, _ uuid.UUID, _ uuid.UUID, input matches.EditInput) (matches.MatchDetail, error) {
			gotInput = input
			return matches.MatchDetail{Match: matches.Match{ID: targetID, State: matches.StateValid}}, nil
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/matches/"+matchID, "raw-token",
			`{"score":{"final":[2,1],"games":[[11,9],[9,11],[11,7]]},"state":"valid"}`))
		if recorder.Code != http.StatusOK {
			t.Fatalf("edit status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if gotInput.State == nil || *gotInput.State != "valid" || gotInput.Score == nil ||
			!gotInput.Score.GamesPresent || len(gotInput.Score.Games) != 3 || gotInput.Score.Final[0] != 2 {
			t.Errorf("edit input = %+v score=%+v", gotInput, gotInput.Score)
		}
	})

	t.Run("edit rejects malformed bodies", func(t *testing.T) {
		for _, body := range []string{
			`{"bogus":true}`,
			`{"score":{"final":[10,7],"games":"bad"}}`,
			`not-json`,
		} {
			fake := &fakeMatchService{}
			fake.edit = func(context.Context, uuid.UUID, uuid.UUID, matches.EditInput) (matches.MatchDetail, error) {
				t.Errorf("service called for malformed body %s", body)
				return matches.MatchDetail{}, nil
			}
			srv, _ := newMatchesTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/matches/"+matchID, "raw-token", body))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400", body, recorder.Code)
			}
		}
	})

	t.Run("edit maps semantic validation errors to 400", func(t *testing.T) {
		for _, body := range []string{
			`{}`,
			`{"state":"disputed"}`,
			`{"score":{"final":[10]}}`,
		} {
			fake := &fakeMatchService{}
			fake.edit = func(context.Context, uuid.UUID, uuid.UUID, matches.EditInput) (matches.MatchDetail, error) {
				return matches.MatchDetail{}, service.ErrValidation
			}
			srv, _ := newMatchesTestServer(t, fake)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPatch, "/api/matches/"+matchID, "raw-token", body))
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400", body, recorder.Code)
			}
		}
	})

	t.Run("duration rejection maps to 409 match_too_short", func(t *testing.T) {
		fake := &fakeMatchService{}
		fake.submitResult = func(context.Context, uuid.UUID, uuid.UUID, matches.ResultInput) (matches.ResultResponse, error) {
			return matches.ResultResponse{}, service.ErrMatchTooShort
		}
		srv, _ := newMatchesTestServer(t, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, groupJSONRequest(http.MethodPost, "/api/matches/"+matchID+"/result", "raw-token", `{"final":[10,7]}`))
		if recorder.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409", recorder.Code)
		}
		envelope := decodeErrorEnvelope(t, recorder)
		if envelope.Error.Code != httpx.CodeMatchTooShort {
			t.Errorf("code = %q, want %q", envelope.Error.Code, httpx.CodeMatchTooShort)
		}
	})
}

func TestLeaderboardAndRivalriesHandlers(t *testing.T) {
	groupID := "01900000-0000-7000-8000-000000000010"
	targetGroup := uuid.MustParse(groupID)

	t.Run("leaderboard passes query and returns body", func(t *testing.T) {
		fakeRatings := &fakeRatingsService{board: ratings.Leaderboard{
			GroupID: targetGroup, Sport: "foosball", Format: "singles",
			Entries: []ratings.LeaderboardEntry{{Rank: 1, UserID: uuid.New(), Name: "Ana", Rating: 1040, MatchesPlayed: 5, Wins: 4, WinRate: 0.8, RecentForm: "WWLWW"}},
		}}
		srv, state := newEngagementTestServer(t, fakeRatings, nil)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/groups/"+groupID+"/leaderboards?sport=foosball&format=singles", "raw-token", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if fakeRatings.calls != 1 || fakeRatings.actorID != state.userID || fakeRatings.groupID != targetGroup ||
			fakeRatings.sport != "foosball" || fakeRatings.format != "singles" {
			t.Errorf("leaderboard call = %+v", fakeRatings)
		}
		var body ratings.Leaderboard
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body.Entries) != 1 || body.Entries[0].RecentForm != "WWLWW" {
			t.Errorf("leaderboard body = %+v, %v", body, err)
		}
	})

	t.Run("leaderboard maps errors", func(t *testing.T) {
		for _, tc := range []struct {
			err    error
			status int
		}{
			{service.ErrValidation, http.StatusBadRequest},
			{service.ErrNotFound, http.StatusNotFound},
		} {
			fakeRatings := &fakeRatingsService{err: tc.err}
			srv, _ := newEngagementTestServer(t, fakeRatings, nil)
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/groups/"+groupID+"/leaderboards?sport=bad&format=singles", "raw-token", nil))
			if recorder.Code != tc.status {
				t.Errorf("error %v: status = %d, want %d", tc.err, recorder.Code, tc.status)
			}
		}
	})

	t.Run("leaderboards unavailable without service", func(t *testing.T) {
		srv, _ := newEngagementTestServer(t, nil, nil)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/groups/"+groupID+"/leaderboards?sport=foosball&format=singles", "raw-token", nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503", recorder.Code)
		}
	})

	t.Run("rivalries passes query and returns body", func(t *testing.T) {
		rivalID := uuid.New()
		fakeEngagement := &fakeEngagementService{rivalries: engagement.Rivalries{
			GroupID: targetGroup, Sport: "foosball", Format: "double",
			Rivals:  []engagement.Rival{{UserID: rivalID, Name: "Bob", Meetings: 3, Wins: 2, Losses: 1}},
			Nemesis: &engagement.Nemesis{UserID: rivalID, Name: "Bob", Losses: 1, Meetings: 3},
		}}
		srv, state := newEngagementTestServer(t, nil, fakeEngagement)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/groups/"+groupID+"/rivalries?sport=foosball&format=double", "raw-token", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		if fakeEngagement.actorID != state.userID || fakeEngagement.groupID != targetGroup ||
			fakeEngagement.sport != "foosball" || fakeEngagement.format != "double" {
			t.Errorf("rivalries call = %+v", fakeEngagement)
		}
		var body engagement.Rivalries
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body.Rivals) != 1 || body.Nemesis == nil {
			t.Errorf("rivalries body = %+v, %v", body, err)
		}
	})
}

func TestEngagementReadHandlers(t *testing.T) {
	unlockedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	newService := func() *fakeEngagementService {
		return &fakeEngagementService{
			xp: engagement.Progress{Total: 100, Level: 2, LevelFloor: 100, NextLevelAt: 400, Progress: 0, LevelSpan: 300, Recent: []engagement.Gain{}},
			achievements: engagement.AchievementList{Achievements: []engagement.Achievement{
				{Code: "first_match", Name: "First match", Unlocked: true, UnlockedAt: &unlockedAt, Progress: 1},
			}},
			streak: engagement.Streak{Timezone: "Europe/Madrid", WeekStart: "2026-12-21", CurrentStreak: 2, LongestStreak: 4, AtRisk: true},
			recap: engagement.Recap{
				WeekStart: "2026-12-21", WeekEnd: "2026-12-27", HasMatches: true, Matches: 2, Wins: 1, Losses: 1,
				RatingDeltas: []engagement.RatingDelta{}, Achievements: []engagement.AchievementUnlock{}, NemesisChanges: []engagement.NemesisChange{},
			},
			profile: engagement.Profile{UserID: uuid.New(), Name: "Ana", IsOwner: false, Achievements: []engagement.Achievement{}},
		}
	}

	t.Run("xp", func(t *testing.T) {
		fake := newService()
		srv, state := newEngagementTestServer(t, nil, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me/xp", "raw-token", nil))
		if recorder.Code != http.StatusOK || fake.actorID != state.userID || fake.calls[0] != "xp" {
			t.Fatalf("xp status=%d call=%+v body=%s", recorder.Code, fake, recorder.Body.String())
		}
		var body engagement.Progress
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Level != 2 || body.Total != 100 {
			t.Errorf("xp body = %+v, %v", body, err)
		}
	})

	t.Run("achievements", func(t *testing.T) {
		fake := newService()
		srv, _ := newEngagementTestServer(t, nil, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me/achievements", "raw-token", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var body engagement.AchievementList
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body.Achievements) != 1 || !body.Achievements[0].Unlocked {
			t.Errorf("achievements body = %+v, %v", body, err)
		}
	})

	t.Run("streak", func(t *testing.T) {
		fake := newService()
		srv, _ := newEngagementTestServer(t, nil, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me/streak", "raw-token", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
		}
		var body engagement.Streak
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.CurrentStreak != 2 || !body.AtRisk {
			t.Errorf("streak body = %+v, %v", body, err)
		}
	})

	t.Run("recap week query and errors", func(t *testing.T) {
		fake := newService()
		srv, _ := newEngagementTestServer(t, nil, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me/recap?week=2026-12-21", "raw-token", nil))
		if recorder.Code != http.StatusOK || fake.week != "2026-12-21" {
			t.Fatalf("recap status=%d week=%q body=%s", recorder.Code, fake.week, recorder.Body.String())
		}
		var body engagement.Recap
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || !body.HasMatches || body.Matches != 2 {
			t.Errorf("recap body = %+v, %v", body, err)
		}

		fake.err = service.ErrValidation
		recorder = httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/me/recap?week=bad", "raw-token", nil))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("invalid week status = %d, want 400", recorder.Code)
		}
	})

	t.Run("profile", func(t *testing.T) {
		fake := newService()
		targetID := uuid.New()
		fake.profile.UserID = targetID
		srv, state := newEngagementTestServer(t, nil, fake)
		recorder := httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/users/"+targetID.String()+"/profile", "raw-token", nil))
		if recorder.Code != http.StatusOK || fake.targetID != targetID || fake.actorID != state.userID {
			t.Fatalf("profile status=%d target=%v actor=%v body=%s", recorder.Code, fake.targetID, fake.actorID, recorder.Body.String())
		}
		var body engagement.Profile
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.UserID != targetID {
			t.Errorf("profile body = %+v, %v", body, err)
		}

		fake.calls = nil
		recorder = httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/users/bogus/profile", "raw-token", nil))
		if recorder.Code != http.StatusNotFound || len(fake.calls) != 0 {
			t.Errorf("invalid profile id status=%d calls=%v", recorder.Code, fake.calls)
		}
	})

	t.Run("engagement endpoints unavailable without service", func(t *testing.T) {
		srv, _ := newEngagementTestServer(t, nil, nil)
		for _, path := range []string{"/api/me/xp", "/api/me/achievements", "/api/me/streak", "/api/me/recap"} {
			recorder := httptest.NewRecorder()
			srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, path, "raw-token", nil))
			if recorder.Code != http.StatusServiceUnavailable {
				t.Errorf("%s status = %d, want 503", path, recorder.Code)
			}
		}
	})
}

func TestNotificationHandlers(t *testing.T) {
	notificationID := uuid.New()
	fake := &fakeEngagementService{notifications: []engagement.Notification{{
		ID: notificationID, Type: "achievement_unlocked", Data: json.RawMessage(`{"achievement_code":"first_match"}`),
		Link: "/profile#achievements",
	}}}
	srv, state := newEngagementTestServer(t, nil, fake)

	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/notifications", "raw-token", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	if fake.actorID != state.userID || fake.limit != 20 {
		t.Errorf("list call actor=%v limit=%d", fake.actorID, fake.limit)
	}
	var body struct {
		Notifications []engagement.Notification `json:"notifications"`
		UnreadCount   int                       `json:"unread_count"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body.Notifications) != 1 || body.Notifications[0].ID != notificationID || body.Notifications[0].Link != "/profile#achievements" || body.UnreadCount != 1 {
		t.Errorf("list body = %+v, %v", body, err)
	}

	recorder = httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/notifications?limit=5", "raw-token", nil))
	if recorder.Code != http.StatusOK || fake.limit != 5 {
		t.Errorf("custom limit status=%d limit=%d", recorder.Code, fake.limit)
	}
	for _, query := range []string{"?limit=0", "?limit=-1", "?limit=abc"} {
		recorder = httptest.NewRecorder()
		srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodGet, "/api/notifications"+query, "raw-token", nil))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400", query, recorder.Code)
		}
	}

	recorder = httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/notifications/"+notificationID.String()+"/read", "raw-token", nil))
	if recorder.Code != http.StatusNoContent || recorder.Body.Len() != 0 {
		t.Fatalf("read status=%d body=%q", recorder.Code, recorder.Body.String())
	}
	if fake.notification != notificationID || fake.actorID != state.userID {
		t.Errorf("read call actor=%v id=%v", fake.actorID, fake.notification)
	}

	fake.err = service.ErrNotFound
	recorder = httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/notifications/"+uuid.NewString()+"/read", "raw-token", nil))
	if recorder.Code != http.StatusNotFound {
		t.Errorf("missing notification status = %d, want 404", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, authenticatedRequest(http.MethodPost, "/api/notifications/not-a-uuid/read", "raw-token", nil))
	if recorder.Code != http.StatusNotFound {
		t.Errorf("invalid notification id status = %d, want 404", recorder.Code)
	}
	// Missing JSON headers are rejected before service.
	req := httptest.NewRequest(http.MethodPost, "/api/notifications/"+notificationID.String()+"/read", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "raw-token"})
	recorder = httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Errorf("read without JSON header status = %d, want 400", recorder.Code)
	}
}
