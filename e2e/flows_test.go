package e2e

import (
	"net/http"
	"testing"
	"time"
)

func TestOnboarding(t *testing.T) {
	resetDatabase(t)
	ana := seedUser(t, "Ana Owner", "ana.owner@example.com")
	ben := seedUser(t, "Ben Player", "ben.player@example.com")
	anaClient := newSessionClient(ana)
	benClient := newSessionClient(ben)

	meResp := do(t, anaClient, http.MethodGet, "/api/me", nil, http.StatusOK)
	me := decodeJSON[meResponse](t, meResp)
	if me.ID != ana.ID || me.Name != ana.Name || me.Email != ana.Email {
		t.Fatalf("GET /api/me = %+v, want %s/%s/%s", me, ana.ID, ana.Name, ana.Email)
	}
	if len(me.Identities) != 1 || me.Identities[0].Provider != "google" {
		t.Fatalf("GET /api/me identities = %+v, want google identity", me.Identities)
	}

	groupResp := do(t, anaClient, http.MethodPost, "/api/groups", map[string]string{
		"name":        "Onboarding Group",
		"description": "Created by the E2E onboarding flow",
	}, http.StatusCreated)
	group := decodeJSON[groupResponse](t, groupResp)
	if group.ID == "" || group.Role != "owner" || group.Name != "Onboarding Group" {
		t.Fatalf("created group = %+v, want owner group", group)
	}

	token := getInviteToken(t, anaClient, group.ID)
	detailResp := do(t, anaClient, http.MethodGet, "/api/groups/"+group.ID, nil, http.StatusOK)
	detail := decodeJSON[groupResponse](t, detailResp)
	if detail.Invite == nil || !detail.Invite.Active || detail.Invite.Token != token {
		t.Fatalf("group detail invite = %+v, want active token %q", detail.Invite, token)
	}

	joined := joinInvite(t, benClient, token)
	if joined.ID != group.ID || joined.Role != "member" || joined.Name != "Onboarding Group" {
		t.Fatalf("joined group = %+v, want group %s as member", joined, group.ID)
	}

	groupsResp := do(t, benClient, http.MethodGet, "/api/groups", nil, http.StatusOK)
	groups := decodeJSON[groupsResponse](t, groupsResp)
	if len(groups.Groups) != 1 || groups.Groups[0].ID != group.ID || groups.Groups[0].Role != "member" {
		t.Fatalf("GET /api/groups = %+v, want member view of %s", groups.Groups, group.ID)
	}

	membersResp := do(t, anaClient, http.MethodGet, "/api/groups/"+group.ID+"/members", nil, http.StatusOK)
	members := decodeJSON[groupMembersResponse](t, membersResp).Members
	if len(members) != 2 {
		t.Fatalf("group members = %+v, want 2 members", members)
	}
	roles := map[string]string{}
	for _, member := range members {
		roles[member.UserID] = member.Role
	}
	if roles[ana.ID] != "owner" || roles[ben.ID] != "member" {
		t.Fatalf("group member roles = %+v, want %s owner and %s member", roles, ana.ID, ben.ID)
	}

	boardResp := do(t, benClient, http.MethodGet,
		"/api/groups/"+group.ID+"/leaderboards?sport=foosball&format=singles", nil, http.StatusOK)
	board := decodeJSON[leaderboardResponse](t, boardResp)
	if board.GroupID != group.ID || len(board.Entries) != 0 {
		t.Fatalf("fresh group leaderboard = %+v, want empty leaderboard for %s", board, group.ID)
	}
}

func TestCreateMatchAndSubmitResult(t *testing.T) {
	resetDatabase(t)
	ana := seedUser(t, "Ana Owner", "ana.owner@example.com")
	ben := seedUser(t, "Ben Player", "ben.player@example.com")
	groupID, anaClient, benClient := setupGroup(t, ana, ben)

	match := createMatch(t, anaClient, groupID)
	stream := openMatchStream(t, anaClient, match.ID)
	snap := expectSnapshot(t, stream, "open", 1)
	if snap.MatchID != match.ID {
		t.Fatalf("snapshot match id = %q, want %q", snap.MatchID, match.ID)
	}
	if len(snap.Match.OpenSlots) != 1 || snap.Match.OpenSlots[0] != "B" {
		t.Fatalf("initial open slots = %v, want [B]", snap.Match.OpenSlots)
	}
	if snap.Match.Score != nil {
		t.Fatalf("initial score = %+v, want nil", snap.Match.Score)
	}

	joined := joinMatch(t, benClient, match.ID, "B")
	if joined.State != "open" || joined.Revision != 2 || len(joined.OpenSlots) != 0 {
		t.Fatalf("joined match = %+v, want open revision 2 with full roster", joined)
	}
	snap = expectSnapshot(t, stream, "open", 2)
	if len(snap.Match.OpenSlots) != 0 || len(snap.Match.Participants) != 2 {
		t.Fatalf("joined snapshot = %+v, want 2 participants and no open slots", snap.Match)
	}

	earlyResp := do(t, anaClient, http.MethodPost, "/api/matches/"+match.ID+"/result", map[string]any{
		"final": []int{10, 7},
	}, http.StatusConflict)
	if earlyResp.ErrorCode() != "match_too_short" {
		t.Fatalf("early result error code = %q, want match_too_short (%s)", earlyResp.ErrorCode(), earlyResp)
	}
	unchanged := getMatch(t, anaClient, match.ID)
	if unchanged.State != "open" || unchanged.Revision != 2 {
		t.Fatalf("match after too-short submission = %s revision %d, want open revision 2",
			unchanged.State, unchanged.Revision)
	}

	backdateMatch(t, match.ID)
	result := submitResult(t, anaClient, match.ID, []int{10, 7})
	if result.Match.ID != match.ID || result.Match.State != "pending" {
		t.Fatalf("submit result = %+v, want pending match %s", result, match.ID)
	}

	snap = expectSnapshot(t, stream, "pending", 3)
	if snap.Match.Score == nil || len(snap.Match.Score.Final) != 2 ||
		snap.Match.Score.Final[0] != 10 || snap.Match.Score.Final[1] != 7 {
		t.Fatalf("pending snapshot score = %+v, want [10 7]", snap.Match.Score)
	}
	if snap.Match.SubmittedBy == nil || *snap.Match.SubmittedBy != ana.ID {
		t.Fatalf("pending snapshot submitted_by = %v, want %s", snap.Match.SubmittedBy, ana.ID)
	}
	if snap.Match.SubmittedAt == nil {
		t.Fatal("pending snapshot submitted_at is nil")
	}
	if !hasEvent(snap.Match.Events, "submitted") {
		t.Fatalf("pending snapshot events = %+v, want submitted event", snap.Match.Events)
	}

	detail := getMatch(t, benClient, match.ID)
	if detail.State != "pending" || detail.Revision != 3 || detail.Score == nil ||
		len(detail.Score.Final) != 2 || detail.Score.Final[0] != 10 || detail.Score.Final[1] != 7 {
		t.Fatalf("match detail after submission = %+v, want pending [10 7] revision 3", detail)
	}

	listResp := do(t, anaClient, http.MethodGet, "/api/groups/"+groupID+"/matches?state=pending&limit=10", nil, http.StatusOK)
	page := decodeJSON[listMatchesResponse](t, listResp)
	if len(page.Matches) != 1 || page.Matches[0].ID != match.ID || page.Matches[0].Revision != 3 {
		t.Fatalf("pending matches list = %+v, want match %s revision 3", page.Matches, match.ID)
	}
}

func TestOpponentVerification(t *testing.T) {
	resetDatabase(t)
	ana := seedUser(t, "Ana Owner", "ana.owner@example.com")
	ben := seedUser(t, "Ben Player", "ben.player@example.com")
	groupID, anaClient, benClient := setupGroup(t, ana, ben)

	match := createMatch(t, anaClient, groupID)
	joinMatch(t, benClient, match.ID, "B")
	backdateMatch(t, match.ID)
	result := submitResult(t, anaClient, match.ID, []int{10, 7})
	if result.Match.State != "pending" {
		t.Fatalf("submit result state = %q, want pending", result.Match.State)
	}

	submittedNotifications := getNotifications(t, benClient)
	if !hasNotification(submittedNotifications.Notifications, "result_submitted", match.ID, "/matches/"+match.ID) {
		t.Fatalf("opponent notifications = %+v, want result_submitted for match %s",
			submittedNotifications.Notifications, match.ID)
	}

	stream := openMatchStream(t, anaClient, match.ID)
	snap := expectSnapshot(t, stream, "pending", 3)
	if snap.Match.Score == nil || snap.Match.SubmittedBy == nil || *snap.Match.SubmittedBy != ana.ID {
		t.Fatalf("pending snapshot = %+v, want score and submitter %s", snap.Match, ana.ID)
	}

	confirmed := confirmResult(t, benClient, match.ID)
	if confirmed.Match.ID != match.ID || confirmed.Match.State != "valid" {
		t.Fatalf("confirm result = %+v, want valid match %s", confirmed, match.ID)
	}
	snap = expectSnapshot(t, stream, "valid", 4)
	if !hasEvent(snap.Match.Events, "confirmed") {
		t.Fatalf("valid snapshot events = %+v, want confirmed event", snap.Match.Events)
	}
	expectStreamClosed(t, stream)

	detail := getMatch(t, anaClient, match.ID)
	if detail.State != "valid" || detail.Revision != 4 {
		t.Fatalf("match detail state/revision = %s/%d, want valid/4", detail.State, detail.Revision)
	}
	if detail.ConfirmedBy == nil || *detail.ConfirmedBy != ben.ID || detail.ConfirmedAt == nil {
		t.Fatalf("match confirmation fields = confirmed_by:%v confirmed_at:%v, want %s/timestamp",
			detail.ConfirmedBy, detail.ConfirmedAt, ben.ID)
	}
	if detail.ValidAt == nil {
		t.Fatal("valid match has nil valid_at")
	}
	if !hasEvent(detail.Events, "confirmed") {
		t.Fatalf("match events = %+v, want confirmed event", detail.Events)
	}

	confirmedNotifications := getNotifications(t, anaClient)
	if !hasNotification(confirmedNotifications.Notifications, "result_confirmed", match.ID, "/matches/"+match.ID) {
		t.Fatalf("submitter notifications = %+v, want result_confirmed for match %s",
			confirmedNotifications.Notifications, match.ID)
	}
}

func TestAutoResolutionAfterTimeout(t *testing.T) {
	resetDatabase(t)
	ana := seedUser(t, "Ana Owner", "ana.owner@example.com")
	ben := seedUser(t, "Ben Player", "ben.player@example.com")
	groupID, anaClient, benClient := setupGroup(t, ana, ben)

	match := createMatch(t, anaClient, groupID)
	joinMatch(t, benClient, match.ID, "B")
	backdateMatch(t, match.ID)

	stream := openMatchStream(t, anaClient, match.ID)
	expectSnapshot(t, stream, "open", 2)

	submitResult(t, anaClient, match.ID, []int{10, 7})
	expectSnapshot(t, stream, "pending", 3)

	snap := expectSnapshot(t, stream, "valid", 4)
	if snap.Match.Score == nil || len(snap.Match.Score.Final) != 2 ||
		snap.Match.Score.Final[0] != 10 || snap.Match.Score.Final[1] != 7 {
		t.Fatalf("auto-validated snapshot score = %+v, want [10 7]", snap.Match.Score)
	}
	if snap.Match.SubmittedBy == nil || *snap.Match.SubmittedBy != ana.ID {
		t.Fatalf("auto-validated snapshot submitted_by = %v, want %s", snap.Match.SubmittedBy, ana.ID)
	}
	if !hasEvent(snap.Match.Events, "auto_validated") {
		t.Fatalf("auto-validated snapshot events = %+v, want auto_validated event", snap.Match.Events)
	}
	expectStreamClosed(t, stream)

	detail := getMatch(t, benClient, match.ID)
	if detail.State != "valid" || detail.Revision != 4 || detail.ValidAt == nil {
		t.Fatalf("auto-validated detail = %+v, want valid revision 4 with valid_at", detail)
	}
	if detail.ConfirmedBy != nil || detail.ConfirmedAt != nil {
		t.Fatalf("auto-validated confirmation fields = %v/%v, want nil", detail.ConfirmedBy, detail.ConfirmedAt)
	}
	if !hasEvent(detail.Events, "auto_validated") {
		t.Fatalf("auto-validated detail events = %+v, want auto_validated", detail.Events)
	}
}

func TestLeaderboardAndProfile(t *testing.T) {
	resetDatabase(t)
	ana := seedUser(t, "Ana Owner", "ana.owner@example.com")
	ben := seedUser(t, "Ben Player", "ben.player@example.com")
	groupID, anaClient, benClient := setupGroup(t, ana, ben)

	const matchCount = 5
	matchIDs := make([]string, 0, matchCount)
	for i := 0; i < matchCount; i++ {
		match := createMatch(t, anaClient, groupID)
		joinMatch(t, benClient, match.ID, "B")
		matchIDs = append(matchIDs, match.ID)
	}
	backdateMatch(t, matchIDs...)
	for _, matchID := range matchIDs {
		submitResult(t, anaClient, matchID, []int{10, 7})
		confirmed := confirmResult(t, benClient, matchID)
		if confirmed.Match.State != "valid" {
			t.Fatalf("match %s state = %q, want valid", matchID, confirmed.Match.State)
		}
	}

	var board leaderboardResponse
	waitFor(t, 30*time.Second, func() bool {
		resp := do(t, anaClient, http.MethodGet,
			"/api/groups/"+groupID+"/leaderboards?sport=foosball&format=singles", nil, http.StatusOK)
		board = decodeJSON[leaderboardResponse](t, resp)
		return len(board.Entries) == 2 &&
			board.Entries[0].MatchesPlayed == matchCount &&
			board.Entries[1].MatchesPlayed == matchCount
	})
	if board.GroupID != groupID || board.Sport != "foosball" || board.Format != "singles" {
		t.Fatalf("leaderboard metadata = %+v, want group %s foosball singles", board, groupID)
	}
	anaEntry, benEntry := board.Entries[0], board.Entries[1]
	if anaEntry.UserID != ana.ID || anaEntry.Rank != 1 || anaEntry.Name != ana.Name {
		t.Fatalf("leaderboard first entry = %+v, want rank 1 %s %s", anaEntry, ana.ID, ana.Name)
	}
	if anaEntry.Wins != 5 || anaEntry.WinRate != 1 || anaEntry.RecentForm != "WWWWW" || anaEntry.Rating <= 1000 {
		t.Fatalf("leaderboard winner entry = %+v, want 5 wins, 100%% win rate, WWWWW and rating > 1000", anaEntry)
	}
	if benEntry.UserID != ben.ID || benEntry.Rank != 2 || benEntry.Name != ben.Name {
		t.Fatalf("leaderboard second entry = %+v, want rank 2 %s %s", benEntry, ben.ID, ben.Name)
	}
	if benEntry.Wins != 0 || benEntry.WinRate != 0 || benEntry.RecentForm != "LLLLL" || benEntry.Rating >= 1000 {
		t.Fatalf("leaderboard loser entry = %+v, want 0 wins, 0%% win rate, LLLLL and rating < 1000", benEntry)
	}

	var peerProfile profileResponse
	waitFor(t, 30*time.Second, func() bool {
		resp := do(t, benClient, http.MethodGet, "/api/users/"+ana.ID+"/profile", nil, http.StatusOK)
		peerProfile = decodeJSON[profileResponse](t, resp)
		return peerProfile.UserID == ana.ID &&
			hasUnlocked(peerProfile.Achievements, "first_match") &&
			hasUnlocked(peerProfile.Achievements, "first_win")
	})
	if peerProfile.IsOwner || peerProfile.Name != ana.Name {
		t.Fatalf("peer profile = %+v, want non-owner profile for %s", peerProfile, ana.Name)
	}

	ownerResp := do(t, anaClient, http.MethodGet, "/api/users/"+ana.ID+"/profile", nil, http.StatusOK)
	ownerProfile := decodeJSON[profileResponse](t, ownerResp)
	if !ownerProfile.IsOwner || ownerProfile.Name != ana.Name || len(ownerProfile.Achievements) != 5 {
		t.Fatalf("owner profile = %+v, want owner profile with full 5-achievement catalog", ownerProfile)
	}
	if !hasUnlocked(ownerProfile.Achievements, "first_match") || !hasUnlocked(ownerProfile.Achievements, "first_win") {
		t.Fatalf("owner profile achievements = %+v, want first_match and first_win unlocked", ownerProfile.Achievements)
	}

	achievementsResp := do(t, anaClient, http.MethodGet, "/api/me/achievements", nil, http.StatusOK)
	achievements := decodeJSON[achievementsResponse](t, achievementsResp)
	if len(achievements.Achievements) != 5 ||
		!hasUnlocked(achievements.Achievements, "first_match") ||
		!hasUnlocked(achievements.Achievements, "first_win") {
		t.Fatalf("GET /api/me/achievements = %+v, want 5 entries with first_match and first_win unlocked",
			achievements.Achievements)
	}

	xpResp := do(t, anaClient, http.MethodGet, "/api/me/xp", nil, http.StatusOK)
	xp := decodeJSON[xpResponse](t, xpResp)
	if xp.Total <= 0 {
		t.Fatalf("GET /api/me/xp total = %d, want positive XP", xp.Total)
	}
}

func hasNotification(notifications []notification, eventType, matchID, link string) bool {
	for _, item := range notifications {
		if item.Type == eventType && item.MatchID != nil && *item.MatchID == matchID && item.Link == link {
			return true
		}
	}
	return false
}
