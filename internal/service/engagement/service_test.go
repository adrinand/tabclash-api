package engagement

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

type fakeStore struct {
	timezones     map[uuid.UUID]string
	profiles      map[uuid.UUID]Profile
	canView       map[[2]uuid.UUID]bool
	catalog       []CatalogEntry
	unlocked      map[uuid.UUID]map[string]time.Time
	history       map[uuid.UUID][]AccountMatch
	xp            map[uuid.UUID]int
	gains         map[uuid.UUID][]Gain
	xpKeys        map[string]int
	meetings      map[uuid.UUID][]OpponentMeeting
	validTimes    map[uuid.UUID][]time.Time
	playerMatches map[uuid.UUID][]PlayerMatch
	ratingChanges map[uuid.UUID][]MatchRatingDelta
	notifications map[uuid.UUID][]Notification
	matches       map[uuid.UUID]MatchEngagementContext
	matchRivalry  map[uuid.UUID]MatchEngagementContext
	memberships   map[uuid.UUID]map[uuid.UUID]bool
	validMatchIDs []uuid.UUID
	confirmations []ConfirmationRef
	now           time.Time
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		timezones:     map[uuid.UUID]string{},
		profiles:      map[uuid.UUID]Profile{},
		canView:       map[[2]uuid.UUID]bool{},
		unlocked:      map[uuid.UUID]map[string]time.Time{},
		history:       map[uuid.UUID][]AccountMatch{},
		xp:            map[uuid.UUID]int{},
		gains:         map[uuid.UUID][]Gain{},
		xpKeys:        map[string]int{},
		meetings:      map[uuid.UUID][]OpponentMeeting{},
		validTimes:    map[uuid.UUID][]time.Time{},
		playerMatches: map[uuid.UUID][]PlayerMatch{},
		ratingChanges: map[uuid.UUID][]MatchRatingDelta{},
		notifications: map[uuid.UUID][]Notification{},
		matches:       map[uuid.UUID]MatchEngagementContext{},
		matchRivalry:  map[uuid.UUID]MatchEngagementContext{},
		memberships:   map[uuid.UUID]map[uuid.UUID]bool{},
		now:           time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC),
	}
}

func (f *fakeStore) GetMembership(_ context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	if f.memberships[groupID][userID] {
		return policy.Membership{UserID: userID, GroupID: groupID, Role: policy.RoleMember}, true, nil
	}
	return policy.Membership{}, false, nil
}

func (f *fakeStore) GetUserTimezone(_ context.Context, userID uuid.UUID) (string, error) {
	if tz, ok := f.timezones[userID]; ok {
		return tz, nil
	}
	return "UTC", nil
}

func (f *fakeStore) GetProfileCard(_ context.Context, userID uuid.UUID) (Profile, error) {
	profile, ok := f.profiles[userID]
	if !ok {
		return Profile{}, service.ErrNotFound
	}
	return profile, nil
}

func (f *fakeStore) CanViewProfile(_ context.Context, viewerID, targetID uuid.UUID) (bool, error) {
	return f.canView[[2]uuid.UUID{viewerID, targetID}], nil
}

func (f *fakeStore) ListAchievements(context.Context) ([]CatalogEntry, error) {
	return f.catalog, nil
}

func (f *fakeStore) ListUserAchievements(_ context.Context, userID uuid.UUID) (map[string]time.Time, error) {
	result := map[string]time.Time{}
	for code, at := range f.unlocked[userID] {
		result[code] = at
	}
	return result, nil
}

func (f *fakeStore) ListAchievementsBetween(_ context.Context, userID uuid.UUID, from, to time.Time) ([]AchievementUnlock, error) {
	result := make([]AchievementUnlock, 0)
	for _, entry := range f.catalog {
		at, ok := f.unlocked[userID][entry.Code]
		if !ok || at.Before(from) || !at.Before(to) {
			continue
		}
		result = append(result, AchievementUnlock{
			Code: entry.Code, Name: entry.Name, Description: entry.Description,
			Icon: entry.Icon, UnlockedAt: at,
		})
	}
	return result, nil
}

func (f *fakeStore) RecordAchievementUnlock(_ context.Context, userID uuid.UUID, code string, now time.Time) (bool, error) {
	if f.unlocked[userID] == nil {
		f.unlocked[userID] = map[string]time.Time{}
	}
	if _, exists := f.unlocked[userID][code]; exists {
		return false, nil
	}
	f.unlocked[userID][code] = now
	f.xp[userID] += XPAchievement
	f.gains[userID] = append(f.gains[userID], Gain{
		Amount: XPAchievement, SourceType: "achievement_unlocked", SourceKey: code,
		AchievementCode: &code, CreatedAt: now,
	})
	f.notifications[userID] = append(f.notifications[userID], Notification{
		ID: uuid.New(), Type: "achievement_unlocked", Data: json.RawMessage(`{"achievement_code":"` + code + `"}`),
		CreatedAt: now,
	})
	return true, nil
}

func (f *fakeStore) ListAccountMatches(_ context.Context, userID uuid.UUID) ([]AccountMatch, error) {
	return f.history[userID], nil
}

func (f *fakeStore) AwardXP(_ context.Context, userID uuid.UUID, amount int, sourceType, sourceKey string, createdAt time.Time) (bool, error) {
	key := userID.String() + ":" + sourceType + ":" + sourceKey
	if f.xpKeys[key] != 0 {
		return false, nil
	}
	f.xpKeys[key] = 1
	f.xp[userID] += amount
	var matchID *uuid.UUID
	if sourceType != "achievement_unlocked" {
		if parsed, err := uuid.Parse(sourceKey); err == nil {
			matchID = &parsed
		}
	}
	f.gains[userID] = append(f.gains[userID], Gain{
		Amount: amount, SourceType: sourceType, SourceKey: sourceKey,
		MatchID: matchID, CreatedAt: createdAt,
	})
	return true, nil
}

func (f *fakeStore) SumXP(_ context.Context, userID uuid.UUID) (int, error) {
	return f.xp[userID], nil
}

func (f *fakeStore) SumXPEarnedBetween(_ context.Context, userID uuid.UUID, from, to time.Time) (int, error) {
	total := 0
	for _, gain := range f.gains[userID] {
		if !gain.CreatedAt.Before(from) && gain.CreatedAt.Before(to) {
			total += gain.Amount
		}
	}
	return total, nil
}

func (f *fakeStore) ListXPGains(_ context.Context, userID uuid.UUID, limit int) ([]Gain, error) {
	gains := append([]Gain(nil), f.gains[userID]...)
	if len(gains) > limit {
		gains = gains[:limit]
	}
	return gains, nil
}

func (f *fakeStore) ListOpponentMeetings(_ context.Context, userID uuid.UUID, groupID *uuid.UUID, sport, format string) ([]OpponentMeeting, error) {
	result := make([]OpponentMeeting, 0)
	for _, meeting := range f.meetings[userID] {
		if groupID != nil && meeting.GroupID != *groupID {
			continue
		}
		if sport != "" && meeting.Sport != sport {
			continue
		}
		if format != "" && meeting.Format != format {
			continue
		}
		result = append(result, meeting)
	}
	return result, nil
}

func (f *fakeStore) ListPlayerMatchTimes(_ context.Context, userID uuid.UUID) ([]time.Time, error) {
	return f.validTimes[userID], nil
}

func (f *fakeStore) ListPlayerMatchesBetween(_ context.Context, userID uuid.UUID, from, to time.Time) ([]PlayerMatch, error) {
	result := make([]PlayerMatch, 0)
	for _, match := range f.playerMatches[userID] {
		if !match.ValidAt.Before(from) && match.ValidAt.Before(to) {
			result = append(result, match)
		}
	}
	return result, nil
}

func (f *fakeStore) ListPlayerMatchRatingChangesBetween(_ context.Context, userID uuid.UUID, from, to time.Time) ([]MatchRatingDelta, error) {
	result := make([]MatchRatingDelta, 0)
	for _, change := range f.ratingChanges[userID] {
		if !change.ValidAt.Before(from) && change.ValidAt.Before(to) {
			result = append(result, change)
		}
	}
	return result, nil
}

func (f *fakeStore) ListNotifications(_ context.Context, userID uuid.UUID, limit int) ([]Notification, error) {
	list := append([]Notification(nil), f.notifications[userID]...)
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func (f *fakeStore) CountUnreadNotifications(_ context.Context, userID uuid.UUID) (int, error) {
	count := 0
	for _, notification := range f.notifications[userID] {
		if notification.ReadAt == nil {
			count++
		}
	}
	return count, nil
}

func (f *fakeStore) MarkNotificationRead(_ context.Context, userID, notificationID uuid.UUID, now time.Time) error {
	for index := range f.notifications[userID] {
		if f.notifications[userID][index].ID == notificationID {
			if f.notifications[userID][index].ReadAt == nil {
				f.notifications[userID][index].ReadAt = &now
			}
			return nil
		}
	}
	return service.ErrNotFound
}

func (f *fakeStore) GetMatchEngagementContext(_ context.Context, matchID uuid.UUID) (MatchEngagementContext, error) {
	match, ok := f.matches[matchID]
	if !ok {
		return MatchEngagementContext{}, service.ErrNotFound
	}
	return match, nil
}

func (f *fakeStore) GetMatchRivalryContext(_ context.Context, matchID, userID uuid.UUID) (uuid.UUID, string, string, bool, error) {
	match, ok := f.matchRivalry[matchID]
	if !ok {
		return uuid.Nil, "", "", false, service.ErrNotFound
	}
	participant := false
	for _, p := range match.Participants {
		if p.UserID == userID {
			participant = true
		}
	}
	return match.GroupID, match.Sport, match.Format, participant, nil
}

func (f *fakeStore) ListValidMatchIDs(context.Context) ([]uuid.UUID, error) {
	return f.validMatchIDs, nil
}

func (f *fakeStore) ListExplicitConfirmations(context.Context) ([]ConfirmationRef, error) {
	return f.confirmations, nil
}

func TestXPLevelsAndProgress(t *testing.T) {
	userID := uuid.New()
	store := newFakeStore()
	svc := NewService(store)
	cases := []struct {
		total     int
		level     int
		floor     int
		next      int
		progress  int
		levelSpan int
	}{
		{0, 1, 0, 100, 0, 100},
		{99, 1, 0, 100, 99, 100},
		{100, 2, 100, 400, 0, 300},
		{399, 2, 100, 400, 299, 300},
		{400, 3, 400, 900, 0, 500},
	}
	for _, tc := range cases {
		store.xp[userID] = tc.total
		got, err := svc.XP(context.Background(), userID)
		if err != nil {
			t.Fatalf("XP(%d) error = %v", tc.total, err)
		}
		if got.Total != tc.total || got.Level != tc.level || got.LevelFloor != tc.floor ||
			got.NextLevelAt != tc.next || got.Progress != tc.progress || got.LevelSpan != tc.levelSpan {
			t.Errorf("XP(%d) = %+v", tc.total, got)
		}
	}
	if _, err := svc.XP(context.Background(), uuid.Nil); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("nil user XP error = %v, want ErrUnauthenticated", err)
	}
}

func sampleCatalog() []CatalogEntry {
	return []CatalogEntry{
		{Code: "first_match", Name: "First match", Description: "Play once", Icon: "flag", CriteriaType: CriteriaValidMatches, Threshold: 1, SortOrder: 10},
		{Code: "first_win", Name: "First win", Description: "Win once", Icon: "trophy", CriteriaType: CriteriaWins, Threshold: 1, SortOrder: 20},
		{Code: "on_fire", Name: "On fire", Description: "Win five in a row", Icon: "fire", CriteriaType: CriteriaWinStreak, Threshold: 5, SortOrder: 30},
		{Code: "regular", Name: "Regular", Description: "Play ten", Icon: "calendar", CriteriaType: CriteriaValidMatches, Threshold: 10, SortOrder: 40},
		{Code: "trusted_verifier", Name: "Trusted verifier", Description: "Confirm ten", Icon: "check", CriteriaType: CriteriaExplicitConfirmations, Threshold: 10, SortOrder: 50},
	}
}

func TestAchievementsLiveProgressAndPermanentUnlocks(t *testing.T) {
	userID := uuid.New()
	store := newFakeStore()
	store.catalog = sampleCatalog()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// W W L W W W W => 7 valid, 6 wins, longest streak 4, 2 explicit confirmations.
	pattern := []bool{true, true, false, true, true, true, true}
	for i, won := range pattern {
		store.history[userID] = append(store.history[userID], AccountMatch{
			MatchID: uuid.New(), SubmittedAt: base.Add(time.Duration(i) * time.Hour),
			Won: won, ConfirmedOpposing: i == 0 || i == 5,
		})
	}
	unlockedAt := base.Add(24 * time.Hour)
	store.unlocked[userID] = map[string]time.Time{"first_match": unlockedAt}
	svc := NewService(store)

	result, err := svc.Achievements(context.Background(), userID)
	if err != nil {
		t.Fatalf("Achievements() error = %v", err)
	}
	if len(result.Achievements) != 5 {
		t.Fatalf("achievements = %d, want 5", len(result.Achievements))
	}
	byCode := map[string]Achievement{}
	for _, item := range result.Achievements {
		byCode[item.Code] = item
	}
	if !byCode["first_match"].Unlocked || byCode["first_match"].UnlockedAt == nil || !byCode["first_match"].UnlockedAt.Equal(unlockedAt) {
		t.Errorf("first_match = %+v, want permanent unlock", byCode["first_match"])
	}
	if byCode["regular"].Progress != 7 || byCode["on_fire"].Progress != 4 || byCode["trusted_verifier"].Progress != 2 {
		t.Errorf("progress = regular %d on_fire %d trusted %d", byCode["regular"].Progress, byCode["on_fire"].Progress, byCode["trusted_verifier"].Progress)
	}
	if byCode["first_match"].Progress != 1 {
		t.Errorf("unlocked progress = %d, want threshold 1", byCode["first_match"].Progress)
	}
	// Add five wins in a row: live evaluation meets On fire threshold.
	store.history[userID] = append(store.history[userID], AccountMatch{MatchID: uuid.New(), SubmittedAt: base.Add(10 * time.Hour), Won: true})
	store.history[userID] = append(store.history[userID], AccountMatch{MatchID: uuid.New(), SubmittedAt: base.Add(11 * time.Hour), Won: true})
	result, err = svc.Achievements(context.Background(), userID)
	if err != nil {
		t.Fatalf("Achievements() error = %v", err)
	}
	for _, item := range result.Achievements {
		if item.Code == "on_fire" && item.Progress != 5 {
			t.Errorf("on_fire progress = %d, want 5", item.Progress)
		}
	}
}

func TestProcessMatchValidAndConfirmationAreIdempotent(t *testing.T) {
	alice, bob := uuid.New(), uuid.New()
	store := newFakeStore()
	store.catalog = sampleCatalog()
	matchID, groupID := uuid.New(), uuid.New()
	validAt := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	confirmedBy := bob
	store.matches[matchID] = MatchEngagementContext{
		MatchID: matchID, GroupID: groupID, Sport: "foosball", Format: "singles",
		State: "valid", ValidAt: &validAt, SubmittedBy: &alice, ConfirmedBy: &confirmedBy,
		Final:        [2]int{10, 7},
		Participants: []MatchParticipant{{UserID: alice, Side: "A"}, {UserID: bob, Side: "B"}},
	}
	store.history[alice] = []AccountMatch{{MatchID: matchID, SubmittedAt: validAt, ValidAt: validAt, Won: true}}
	store.history[bob] = []AccountMatch{{MatchID: matchID, SubmittedAt: validAt, ValidAt: validAt, Won: false, ConfirmedOpposing: true}}
	store.now = validAt.Add(48 * time.Hour)
	svc := NewService(store)
	svc.now = func() time.Time { return store.now }
	ctx := context.Background()

	if err := svc.ProcessMatchValid(ctx, matchID); err != nil {
		t.Fatalf("ProcessMatchValid() error = %v", err)
	}
	if store.xp[alice] != XPValidMatch+XPWin+2*XPAchievement {
		t.Errorf("alice xp = %d, want %d", store.xp[alice], XPValidMatch+XPWin+2*XPAchievement)
	}
	if store.xp[bob] != XPValidMatch+XPAchievement {
		t.Errorf("bob xp = %d, want %d", store.xp[bob], XPValidMatch+XPAchievement)
	}
	if store.unlocked[alice]["first_match"].IsZero() || store.unlocked[alice]["first_win"].IsZero() || store.unlocked[bob]["first_match"].IsZero() {
		t.Errorf("unlocks alice=%v bob=%v", store.unlocked[alice], store.unlocked[bob])
	}
	if !store.unlocked[alice]["first_match"].Equal(validAt) || !store.unlocked[bob]["first_match"].Equal(validAt) {
		t.Errorf("unlock timestamps alice=%v bob=%v, want %v", store.unlocked[alice]["first_match"], store.unlocked[bob]["first_match"], validAt)
	}
	for _, check := range []struct {
		user uuid.UUID
		kind string
	}{{alice, "valid_match"}, {alice, "match_win"}, {bob, "valid_match"}, {alice, "achievement_unlocked"}, {bob, "achievement_unlocked"}} {
		gain, ok := findGain(store.gains[check.user], check.kind)
		if !ok || !gain.CreatedAt.Equal(validAt) {
			t.Errorf("gain %s for %v = %+v, %v; want created_at %v", check.kind, check.user, gain, ok, validAt)
		}
	}
	// Replay is idempotent: same XP totals and no duplicate notifications.
	notificationsBefore := len(store.notifications[alice]) + len(store.notifications[bob])
	if err := svc.ProcessMatchValid(ctx, matchID); err != nil {
		t.Fatalf("ProcessMatchValid(replay) error = %v", err)
	}
	if store.xp[alice] != XPValidMatch+XPWin+2*XPAchievement || store.xp[bob] != XPValidMatch+XPAchievement {
		t.Errorf("xp after replay alice=%d bob=%d", store.xp[alice], store.xp[bob])
	}
	if got := len(store.notifications[alice]) + len(store.notifications[bob]); got != notificationsBefore {
		t.Errorf("notifications after replay = %d, want %d", got, notificationsBefore)
	}

	// Only the explicit opposing confirmer gets confirmation XP.
	if err := svc.ProcessConfirmation(ctx, matchID, alice); err != nil {
		t.Fatalf("ProcessConfirmation(submitter) error = %v", err)
	}
	if store.xp[alice] != XPValidMatch+XPWin+2*XPAchievement {
		t.Errorf("alice got confirmation XP: %d", store.xp[alice])
	}
	if err := svc.ProcessConfirmation(ctx, matchID, bob); err != nil {
		t.Fatalf("ProcessConfirmation(opponent) error = %v", err)
	}
	if store.xp[bob] != XPValidMatch+XPAchievement+XPExplicitConfirmation {
		t.Errorf("bob xp = %d, want explicit confirmation XP", store.xp[bob])
	}
	if gain, ok := findGain(store.gains[bob], "explicit_confirmation"); !ok || !gain.CreatedAt.Equal(validAt) {
		t.Errorf("confirmation gain = %+v, %v; want created_at %v", gain, ok, validAt)
	}
	if err := svc.ProcessConfirmation(ctx, matchID, bob); err != nil {
		t.Fatalf("ProcessConfirmation(replay) error = %v", err)
	}
	if store.xp[bob] != XPValidMatch+XPAchievement+XPExplicitConfirmation {
		t.Errorf("bob xp after replay = %d", store.xp[bob])
	}
	if len(store.notifications[bob]) == 0 || store.notifications[bob][0].Type != "achievement_unlocked" {
		t.Errorf("bob notifications = %+v", store.notifications[bob])
	}
}

func TestProfileHidesLockedBadgesFromViewers(t *testing.T) {
	owner, viewer, outsider := uuid.New(), uuid.New(), uuid.New()
	store := newFakeStore()
	store.catalog = sampleCatalog()
	store.profiles[owner] = Profile{UserID: owner, Name: "Owner"}
	store.canView[[2]uuid.UUID{viewer, owner}] = true
	store.history[owner] = []AccountMatch{{MatchID: uuid.New(), Won: true}, {MatchID: uuid.New(), Won: true}}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	store.unlocked[owner] = map[string]time.Time{"first_match": at}
	svc := NewService(store)

	ownerView, err := svc.Profile(context.Background(), owner, owner)
	if err != nil {
		t.Fatalf("Profile(owner) error = %v", err)
	}
	if !ownerView.IsOwner || len(ownerView.Achievements) != 5 {
		t.Errorf("owner profile = %+v", ownerView)
	}
	for _, item := range ownerView.Achievements {
		if item.Code == "first_win" && (item.Unlocked || item.Progress != 1) {
			t.Errorf("locked achievement owner progress = %+v", item)
		}
	}
	viewerView, err := svc.Profile(context.Background(), viewer, owner)
	if err != nil {
		t.Fatalf("Profile(viewer) error = %v", err)
	}
	if viewerView.IsOwner || len(viewerView.Achievements) != 1 || viewerView.Achievements[0].Code != "first_match" {
		t.Errorf("viewer profile = %+v", viewerView)
	}
	if _, err := svc.Profile(context.Background(), outsider, owner); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("outsider profile error = %v, want ErrNotFound", err)
	}
}

func TestRivalriesNemesisAndPrivacy(t *testing.T) {
	userID, rivalX, rivalY, rivalZ, rivalW := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	groupID := uuid.New()
	store := newFakeStore()
	store.memberships[groupID] = map[uuid.UUID]bool{userID: true}
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	addMeetings := func(opp uuid.UUID, name string, count int, losses int, start int) {
		for i := 0; i < count; i++ {
			store.meetings[userID] = append(store.meetings[userID], OpponentMeeting{
				MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles",
				SubmittedAt: base.Add(time.Duration(start+i) * time.Hour),
				OpponentID:  opp, OpponentName: name, Won: i >= losses,
			})
		}
	}
	addMeetings(rivalZ, "Zed", 4, 1, 100)
	addMeetings(rivalX, "Xena", 3, 2, 10)
	addMeetings(rivalY, "Yara", 3, 2, 20)
	addMeetings(rivalW, "Wade", 2, 2, 5)
	store.matchRivalry[uuid.New()] = MatchEngagementContext{}
	svc := NewService(store)

	result, err := svc.Rivalries(context.Background(), userID, groupID, "foosball", "singles")
	if err != nil {
		t.Fatalf("Rivalries() error = %v", err)
	}
	if len(result.Rivals) != 3 {
		t.Fatalf("rivals = %+v, want top 3", result.Rivals)
	}
	if result.Rivals[0].UserID != rivalZ || result.Rivals[0].Meetings != 4 || result.Rivals[0].Wins != 3 || result.Rivals[0].Losses != 1 {
		t.Errorf("top rival = %+v", result.Rivals[0])
	}
	if result.Rivals[1].UserID != rivalX || result.Rivals[2].UserID != rivalY {
		t.Errorf("rival tiebreak order = %v, %v; want Xena then Yara", result.Rivals[1].Name, result.Rivals[2].Name)
	}
	if !result.Rivals[0].LastPlayed.Equal(base.Add(103 * time.Hour)) {
		t.Errorf("last played = %v", result.Rivals[0].LastPlayed)
	}
	if result.Nemesis == nil || result.Nemesis.UserID != rivalX || result.Nemesis.Losses != 2 || result.Nemesis.Meetings != 3 {
		t.Errorf("nemesis = %+v, want Xena", result.Nemesis)
	}

	if _, err := svc.Rivalries(context.Background(), rivalX, groupID, "foosball", "singles"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("non-member rivalries error = %v, want ErrNotFound", err)
	}
	if _, err := svc.Rivalries(context.Background(), userID, groupID, "chess", "singles"); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid sport error = %v, want ErrValidation", err)
	}
}

func TestMatchHeadToHeadParticipantOnly(t *testing.T) {
	userID, other, groupID, matchID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	store := newFakeStore()
	store.memberships[groupID] = map[uuid.UUID]bool{userID: true}
	store.matchRivalry[matchID] = MatchEngagementContext{
		GroupID: groupID, Sport: "foosball", Format: "singles",
		Participants: []MatchParticipant{{UserID: userID}, {UserID: other}},
	}
	store.meetings[userID] = []OpponentMeeting{{
		MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles",
		SubmittedAt: time.Now(), OpponentID: other, OpponentName: "Other", Won: true,
	}}
	svc := NewService(store)

	snippet, err := svc.MatchHeadToHead(context.Background(), userID, matchID)
	if err != nil || snippet == nil || len(snippet.Opponents) != 1 || snippet.Opponents[0].Name != "Other" {
		t.Fatalf("MatchHeadToHead(participant) = %+v, %v", snippet, err)
	}
	nonParticipant, err := svc.MatchHeadToHead(context.Background(), uuid.New(), matchID)
	if err != nil || nonParticipant != nil {
		t.Errorf("MatchHeadToHead(non-participant) = %+v, %v; want nil", nonParticipant, err)
	}
	missing, err := svc.MatchHeadToHead(context.Background(), userID, uuid.New())
	if err != nil || missing != nil {
		t.Errorf("MatchHeadToHead(missing) = %+v, %v; want nil", missing, err)
	}
}

func TestStreakUsesUserLocalMondayWeeks(t *testing.T) {
	userID := uuid.New()
	store := newFakeStore()
	store.timezones[userID] = "Europe/Madrid"
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) // Wednesday
	// Sunday 23:30 UTC is Monday 00:30 in Madrid and belongs to the next local week.
	store.validTimes[userID] = []time.Time{
		time.Date(2026, 12, 13, 23, 30, 0, 0, time.UTC), // Mon 2026-12-14 local week
		time.Date(2026, 12, 20, 23, 30, 0, 0, time.UTC), // Mon 2026-12-21 local week
		time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC),  // current local week (2026-12-28)
	}
	svc := NewService(store)
	svc.now = func() time.Time { return now }
	streak, err := svc.Streak(context.Background(), userID)
	if err != nil {
		t.Fatalf("Streak() error = %v", err)
	}
	if streak.Timezone != "Europe/Madrid" || streak.WeekStart != "2026-12-28" ||
		streak.CurrentStreak != 3 || streak.LongestStreak != 3 ||
		!streak.CurrentWeekHasMatch || streak.AtRisk {
		t.Errorf("streak = %+v", streak)
	}

	// Without a match in the current week, the streak is maintained but at risk.
	store.validTimes[userID] = store.validTimes[userID][:2]
	streak, err = svc.Streak(context.Background(), userID)
	if err != nil {
		t.Fatalf("Streak(at risk) error = %v", err)
	}
	if streak.CurrentStreak != 2 || streak.LongestStreak != 2 || streak.CurrentWeekHasMatch || !streak.AtRisk {
		t.Errorf("at-risk streak = %+v", streak)
	}
	// A gap breaks the current streak while keeping the longest historical run.
	store.validTimes[userID] = []time.Time{
		time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC),
	}
	streak, err = svc.Streak(context.Background(), userID)
	if err != nil {
		t.Fatalf("Streak(gap) error = %v", err)
	}
	if streak.CurrentStreak != 1 || streak.LongestStreak != 3 || streak.AtRisk {
		t.Errorf("gap streak = %+v", streak)
	}
}

func TestRecapIncludesWeekDetailsAndExcludesFriendliesFromRatings(t *testing.T) {
	userID, groupID := uuid.New(), uuid.New()
	store := newFakeStore()
	weekStart := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	store.playerMatches[userID] = []PlayerMatch{
		{MatchID: uuid.New(), GroupID: groupID, GroupName: "Demo", Sport: "foosball", Format: "singles", ValidAt: weekStart.Add(24 * time.Hour), Friendly: true, Final: [2]int{10, 5}, Side: "A", OpponentNames: []string{"Bob"}},
		{MatchID: uuid.New(), GroupID: groupID, GroupName: "Demo", Sport: "foosball", Format: "singles", ValidAt: weekStart.Add(48 * time.Hour), Final: [2]int{10, 7}, Side: "A", OpponentNames: []string{"Cara"}},
		{MatchID: uuid.New(), GroupID: groupID, GroupName: "Demo", Sport: "foosball", Format: "singles", ValidAt: weekStart.Add(72 * time.Hour), Final: [2]int{5, 10}, Side: "A", OpponentNames: []string{"Dani"}},
	}
	winMatchID := store.playerMatches[userID][1].MatchID
	lossMatchID := store.playerMatches[userID][2].MatchID
	store.ratingChanges[userID] = []MatchRatingDelta{
		{MatchID: winMatchID, GroupID: groupID, GroupName: "Demo", Sport: "foosball", Format: "singles", ValidAt: weekStart.Add(48 * time.Hour), Delta: 15},
		{MatchID: lossMatchID, GroupID: groupID, GroupName: "Demo", Sport: "foosball", Format: "singles", ValidAt: weekStart.Add(72 * time.Hour), Delta: -10},
	}
	store.gains[userID] = []Gain{{Amount: 27, SourceType: "valid_match", CreatedAt: weekStart.Add(50 * time.Hour)}}
	store.catalog = sampleCatalog()
	store.unlocked[userID] = map[string]time.Time{"first_match": weekStart.Add(25 * time.Hour)}

	nOpponent := uuid.New()
	store.meetings[userID] = []OpponentMeeting{
		// Before the week: Nemesis A has two losses in three meetings.
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(-48 * time.Hour), OpponentID: uuid.New(), OpponentName: "Alice", Won: false},
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(-47 * time.Hour), OpponentID: uuid.New(), OpponentName: "Nope", Won: false},
	}
	// Simplify by using stable IDs: before week opponent A loses twice in 3 meetings.
	aID := store.meetings[userID][0].OpponentID
	store.meetings[userID][0].OpponentName = "Alice"
	store.meetings[userID] = []OpponentMeeting{
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(-72 * time.Hour), OpponentID: aID, OpponentName: "Alice", Won: false},
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(-56 * time.Hour), OpponentID: aID, OpponentName: "Alice", Won: false},
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(-40 * time.Hour), OpponentID: aID, OpponentName: "Alice", Won: true},
		// During the week: Nemesis B loses three times in three meetings.
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(24 * time.Hour), OpponentID: nOpponent, OpponentName: "Bob", Won: false},
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(48 * time.Hour), OpponentID: nOpponent, OpponentName: "Bob", Won: false},
		{MatchID: uuid.New(), GroupID: groupID, Sport: "foosball", Format: "singles", SubmittedAt: weekStart.Add(72 * time.Hour), OpponentID: nOpponent, OpponentName: "Bob", Won: false},
	}
	for i := range store.meetings[userID] {
		store.meetings[userID][i].ValidAt = store.meetings[userID][i].SubmittedAt
	}
	svc := NewService(store)
	svc.now = func() time.Time { return weekStart.Add(96 * time.Hour) }

	recap, err := svc.Recap(context.Background(), userID, "2026-12-21")
	if err != nil {
		t.Fatalf("Recap() error = %v", err)
	}
	if !recap.HasMatches || recap.WeekStart != "2026-12-21" || recap.WeekEnd != "2026-12-27" ||
		!recap.StartsAt.Equal(weekStart) || !recap.EndsAt.Equal(weekStart.AddDate(0, 0, 7)) {
		t.Errorf("recap week = %+v", recap)
	}
	if recap.Matches != 3 || recap.Wins != 2 || recap.Losses != 1 {
		t.Errorf("recap counts = matches %d wins %d losses %d", recap.Matches, recap.Wins, recap.Losses)
	}
	if recap.XPEarned != 27 || len(recap.Achievements) != 1 || recap.Achievements[0].Code != "first_match" {
		t.Errorf("recap xp/achievements = %d %+v", recap.XPEarned, recap.Achievements)
	}
	if len(recap.RatingDeltas) != 1 || recap.RatingDeltas[0].Delta != 5 || recap.RatingDeltas[0].Matches != 2 {
		t.Errorf("rating deltas = %+v, want delta 5 across 2 matches", recap.RatingDeltas)
	}
	if recap.BestWin == nil || recap.BestWin.MatchID != winMatchID || recap.BestWin.RatingDelta != 15 ||
		recap.BestWin.Final[0] != 10 || len(recap.BestWin.Opponents) != 1 || recap.BestWin.Opponents[0] != "Cara" ||
		!recap.BestWin.ValidAt.Equal(weekStart.Add(48*time.Hour)) {
		t.Errorf("best win = %+v", recap.BestWin)
	}
	if len(recap.NemesisChanges) != 1 {
		t.Fatalf("nemesis changes = %+v, want 1", recap.NemesisChanges)
	}
	change := recap.NemesisChanges[0]
	if change.Before == nil || change.Before.Name != "Alice" || change.After == nil || change.After.Name != "Bob" {
		t.Errorf("nemesis change = %+v", change)
	}

	// No matches in the week returns an empty recap without details.
	empty, err := svc.Recap(context.Background(), userID, "2026-11-30")
	if err != nil {
		t.Fatalf("Recap(empty) error = %v", err)
	}
	if empty.HasMatches || empty.Matches != 0 || len(empty.RatingDeltas) != 0 || len(empty.Achievements) != 0 || len(empty.NemesisChanges) != 0 {
		t.Errorf("empty recap = %+v", empty)
	}
	if _, err := svc.Recap(context.Background(), userID, "invalid"); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid week error = %v, want ErrValidation", err)
	}
}

func TestRecapUsesAgreementWeekAndKeepsAwardsWithoutMatches(t *testing.T) {
	userID, groupID := uuid.New(), uuid.New()
	store := newFakeStore()
	agreement := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	store.playerMatches[userID] = []PlayerMatch{{
		MatchID: uuid.New(), GroupID: groupID, GroupName: "Demo",
		Sport: "foosball", Format: "singles", ValidAt: agreement,
		Final: [2]int{10, 5}, Side: "A", OpponentNames: []string{"Bob"},
	}}
	svc := NewService(store)
	svc.now = func() time.Time { return agreement.Add(24 * time.Hour) }

	submittedWeek, err := svc.Recap(context.Background(), userID, "2026-12-14")
	if err != nil {
		t.Fatalf("Recap(submitted week) error = %v", err)
	}
	if submittedWeek.HasMatches || submittedWeek.Matches != 0 {
		t.Errorf("submitted week recap = %+v, want no matches", submittedWeek)
	}
	agreementWeek, err := svc.Recap(context.Background(), userID, "2026-12-21")
	if err != nil {
		t.Fatalf("Recap(agreement week) error = %v", err)
	}
	if !agreementWeek.HasMatches || agreementWeek.Matches != 1 || agreementWeek.Wins != 1 || agreementWeek.Losses != 0 {
		t.Errorf("agreement week recap = %+v, want one win", agreementWeek)
	}

	// Backfilled awards in a week with no matches are still returned.
	awardAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	store.gains[userID] = []Gain{{Amount: XPAchievement, SourceType: "achievement_unlocked", SourceKey: "first_match", CreatedAt: awardAt}}
	store.catalog = sampleCatalog()
	store.unlocked[userID] = map[string]time.Time{"first_match": awardAt}
	noMatchWeek, err := svc.Recap(context.Background(), userID, "2026-11-30")
	if err != nil {
		t.Fatalf("Recap(no matches) error = %v", err)
	}
	if noMatchWeek.HasMatches || noMatchWeek.XPEarned != XPAchievement || len(noMatchWeek.Achievements) != 1 || noMatchWeek.Achievements[0].Code != "first_match" {
		t.Errorf("no-match recap = %+v, want achievement XP and unlock", noMatchWeek)
	}
}

func TestNotificationsListAndRead(t *testing.T) {
	userID := uuid.New()
	store := newFakeStore()
	notificationID := uuid.New()
	store.notifications[userID] = []Notification{{
		ID: notificationID, Type: "achievement_unlocked",
		Data: json.RawMessage(`{"achievement_code":"first_match"}`),
	}}
	svc := NewService(store)

	list, err := svc.ListNotifications(context.Background(), userID, 0)
	if err != nil || len(list.Notifications) != 1 || list.Notifications[0].ID != notificationID {
		t.Fatalf("ListNotifications() = %+v, %v", list, err)
	}
	if list.Notifications[0].Link != "/profile#achievements" {
		t.Errorf("achievement link = %q, want /profile#achievements", list.Notifications[0].Link)
	}
	if list.UnreadCount != 1 {
		t.Errorf("unread count = %d, want 1", list.UnreadCount)
	}
	if err := svc.MarkNotificationRead(context.Background(), userID, notificationID); err != nil {
		t.Fatalf("MarkNotificationRead() error = %v", err)
	}
	if store.notifications[userID][0].ReadAt == nil {
		t.Error("notification read_at is nil")
	}
	list, err = svc.ListNotifications(context.Background(), userID, 0)
	if err != nil || list.UnreadCount != 0 {
		t.Fatalf("ListNotifications(after read) = %+v, %v; want unread 0", list, err)
	}
	if err := svc.MarkNotificationRead(context.Background(), userID, uuid.New()); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("missing notification error = %v, want ErrNotFound", err)
	}
}

func TestBackfillAwardsHistoricalProgress(t *testing.T) {
	userID := uuid.New()
	store := newFakeStore()
	store.catalog = sampleCatalog()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	matchIDs := make([]uuid.UUID, 0, 5)
	validAts := make([]time.Time, 0, 5)
	for i := 0; i < 5; i++ {
		matchID := uuid.New()
		validAt := base.Add(time.Duration(i) * time.Hour)
		matchIDs = append(matchIDs, matchID)
		validAts = append(validAts, validAt)
		store.matches[matchID] = MatchEngagementContext{
			MatchID: matchID, Sport: "foosball", Format: "singles", State: "valid", ValidAt: &validAt,
			Final:        [2]int{10, 5},
			Participants: []MatchParticipant{{UserID: userID, Side: "A"}},
		}
		store.history[userID] = append(store.history[userID], AccountMatch{
			MatchID: matchID, SubmittedAt: validAt, ValidAt: validAt, Won: true,
		})
	}
	store.validMatchIDs = matchIDs
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	svc := NewService(store)
	svc.now = func() time.Time { return now }

	if err := svc.Backfill(context.Background()); err != nil {
		t.Fatalf("Backfill() error = %v", err)
	}
	if store.xp[userID] != 5*(XPValidMatch+XPWin)+3*XPAchievement {
		t.Errorf("xp = %d, want match/win and three achievement awards", store.xp[userID])
	}
	if at := store.unlocked[userID]["first_match"]; !at.Equal(validAts[0]) {
		t.Errorf("first_match unlock timestamp = %v, want %v", at, validAts[0])
	}
	if at := store.unlocked[userID]["first_win"]; !at.Equal(validAts[0]) {
		t.Errorf("first_win unlock timestamp = %v, want %v", at, validAts[0])
	}
	if at := store.unlocked[userID]["on_fire"]; !at.Equal(validAts[4]) {
		t.Errorf("on_fire unlock timestamp = %v, want %v", at, validAts[4])
	}
	if _, ok := store.unlocked[userID]["regular"]; ok {
		t.Errorf("regular unlocked with only 5 matches")
	}
}

func TestAchievementUnlockUsesEarliestAgreementTime(t *testing.T) {
	userID := uuid.New()
	store := newFakeStore()
	store.catalog = sampleCatalog()
	submittedFirst := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	validEarlier := submittedFirst.Add(-time.Hour)
	validLater := submittedFirst.Add(time.Hour)
	earlyMatch, lateMatch := uuid.New(), uuid.New()
	for _, match := range []struct {
		id        uuid.UUID
		submitted time.Time
		validAt   time.Time
	}{
		{lateMatch, submittedFirst, validLater},
		{earlyMatch, submittedFirst.Add(30 * time.Minute), validEarlier},
	} {
		validAt := match.validAt
		store.matches[match.id] = MatchEngagementContext{
			MatchID: match.id, Sport: "foosball", Format: "singles", State: "valid", ValidAt: &validAt,
			Final:        [2]int{10, 5},
			Participants: []MatchParticipant{{UserID: userID, Side: "A"}},
		}
		store.history[userID] = append(store.history[userID], AccountMatch{
			MatchID: match.id, SubmittedAt: match.submitted, ValidAt: validAt, Won: true,
		})
	}
	svc := NewService(store)
	ctx := context.Background()

	// Processing the later agreement first must still stamp the earlier trigger.
	if err := svc.ProcessMatchValid(ctx, lateMatch); err != nil {
		t.Fatalf("ProcessMatchValid(late) error = %v", err)
	}
	if at := store.unlocked[userID]["first_match"]; !at.Equal(validEarlier) {
		t.Errorf("first_match unlock timestamp = %v, want earliest agreement %v", at, validEarlier)
	}
	if at := store.unlocked[userID]["first_win"]; !at.Equal(validEarlier) {
		t.Errorf("first_win unlock timestamp = %v, want earliest agreement %v", at, validEarlier)
	}
	if err := svc.ProcessMatchValid(ctx, earlyMatch); err != nil {
		t.Fatalf("ProcessMatchValid(early) error = %v", err)
	}
	if at := store.unlocked[userID]["first_match"]; !at.Equal(validEarlier) {
		t.Errorf("first_match unlock timestamp after early job = %v, want %v", at, validEarlier)
	}
}

func findGain(gains []Gain, sourceType string) (Gain, bool) {
	for _, gain := range gains {
		if gain.SourceType == sourceType {
			return gain, true
		}
	}
	return Gain{}, false
}
