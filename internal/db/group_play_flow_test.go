package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adrinand/tabclash-api/internal/scheduling"
	"github.com/adrinand/tabclash-api/internal/service"
	engagementsvc "github.com/adrinand/tabclash-api/internal/service/engagement"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	matchessvc "github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	ratingssvc "github.com/adrinand/tabclash-api/internal/service/ratings"
	"github.com/adrinand/tabclash-api/internal/store"
)

func TestGroupOnlyEngagementFlow(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "last")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	ownerID, memberID, removedID := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{ownerID, memberID, removedID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Player')`, id)
	}
	groupID := uuid.New()
	rawSettings, err := json.Marshal(groups.DefaultSettings())
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	execOK(t, pool, `
		INSERT INTO groups (id, created_by, name, settings)
		VALUES ($1, $2, 'Demo Group', $3::jsonb)
	`, groupID, ownerID, string(rawSettings))
	execOK(t, pool, `
		INSERT INTO memberships (user_id, group_id, role) VALUES
			($1, $4, 'owner'),
			($2, $4, 'member'),
			($3, $4, 'member')
	`, ownerID, memberID, removedID, groupID)
	execOK(t, pool, `DELETE FROM memberships WHERE group_id = $1 AND user_id = $2`, groupID, removedID)

	rowCount := func(query string, args ...any) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			t.Fatalf("count query failed: %v\nquery: %s", err, query)
		}
		return count
	}

	policyService := policy.NewPolicyService()
	matchesStore := store.NewMatchesStore(pool)
	matchesService := matchessvc.NewService(matchesStore, policyService, groups.NewRules(), newLiveValkeyBroker(t), nil, matchessvc.Timings{}, nil)
	ratingsStore := store.NewRatingsStore(pool)
	ratingsService := ratingssvc.NewService(ratingsStore)
	engagementStore := store.NewEngagementStore(pool)
	engagementService := engagementsvc.NewService(engagementStore)

	match, err := matchesService.CreateGroupMatch(ctx, ownerID, groupID, matchessvc.CreateInput{
		Sport: matchessvc.SportFoosball, Format: matchessvc.FormatSingles,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM group_rating_seeds WHERE user_id = $1 AND group_id = $2 AND seed = 1000`, ownerID, groupID); got != 1 {
		t.Errorf("creator rating seed rows = %d, want 1", got)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind IN ('match_reminder', 'match_expiry')`); got != 2 {
		t.Errorf("open match jobs = %d, want 2", got)
	}

	if match.Revision != 1 || match.State != matchessvc.StateOpen {
		t.Fatalf("created match = revision %d state %q; want 1 open", match.Revision, match.State)
	}
	if _, err := matchesService.Join(ctx, removedID, match.ID, matchessvc.SideB); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("Join(removed member) error = %v, want ErrNotFound", err)
	}
	if _, err := matchesService.Join(ctx, uuid.New(), match.ID, matchessvc.SideB); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("Join(outsider) error = %v, want ErrNotFound", err)
	}
	joined, err := matchesService.Join(ctx, memberID, match.ID, matchessvc.SideB)
	if err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	if joined.Revision != 2 || joined.State != matchessvc.StateOpen {
		t.Fatalf("Joined match = revision %d state %q; want 2 open", joined.Revision, joined.State)
	}
	execOK(t, pool, `UPDATE matches SET created_at = now() - interval '2 minutes' WHERE id = $1`, match.ID)
	execOK(t, pool, `UPDATE match_participants SET accepted_at = now() - interval '2 minutes' WHERE match_id = $1`, match.ID)
	if _, err := matchesService.SubmitResult(ctx, ownerID, match.ID, matchessvc.ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'result_auto_validate'`); got != 1 {
		t.Errorf("auto validate jobs = %d, want 1", got)
	}
	if _, err := matchesService.Confirm(ctx, memberID, match.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	var confirmedBy uuid.UUID
	var confirmedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM matches WHERE id = $1`, match.ID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query confirmed match: %v", err)
	}
	if confirmedBy != memberID || confirmedAt == nil {
		t.Errorf("confirmed_by=%v confirmed_at=%v", confirmedBy, confirmedAt)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_apply'`); got != 1 {
		t.Errorf("rating jobs = %d, want 1", got)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind IN ('engagement_match_valid', 'engagement_confirmation')`); got != 2 {
		t.Errorf("engagement jobs = %d, want 2", got)
	}

	// Incremental rating application: 1000 vs 1000, winner gets +20 with K=40.
	if err := ratingsService.Apply(ctx, match.ID); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	var ownerRating, memberRating, ownerPlayed, memberPlayed, ownerWins, memberWins int
	var ownerForm, memberForm string
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played, wins, recent_form FROM rating_snapshots
		WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'
	`, ownerID, groupID).Scan(&ownerRating, &ownerPlayed, &ownerWins, &ownerForm); err != nil {
		t.Fatalf("query owner snapshot: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played, wins, recent_form FROM rating_snapshots
		WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'
	`, memberID, groupID).Scan(&memberRating, &memberPlayed, &memberWins, &memberForm); err != nil {
		t.Fatalf("query member snapshot: %v", err)
	}
	if ownerRating != 1020 || memberRating != 980 || ownerPlayed != 1 || memberPlayed != 1 ||
		ownerWins != 1 || memberWins != 0 || ownerForm != "W" || memberForm != "L" {
		t.Errorf("snapshots = owner %d/%d/%d/%q member %d/%d/%d/%q",
			ownerRating, ownerPlayed, ownerWins, ownerForm, memberRating, memberPlayed, memberWins, memberForm)
	}
	if got := rowCount(`SELECT count(*) FROM rating_changes WHERE group_id = $1`, groupID); got != 2 {
		t.Errorf("rating change rows = %d, want 2", got)
	}
	if err := ratingsService.Apply(ctx, match.ID); err != nil {
		t.Fatalf("Apply(replay) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM rating_changes WHERE group_id = $1`, groupID); got != 2 {
		t.Errorf("rating changes after replay = %d, want 2", got)
	}
	var appliedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT rating_applied_at FROM matches WHERE id = $1`, match.ID).Scan(&appliedAt); err != nil || appliedAt == nil {
		t.Errorf("rating_applied_at = %v, %v; want set", appliedAt, err)
	}
	leaderboard, err := ratingsService.Leaderboard(ctx, ownerID, groupID, "foosball", "singles")
	if err != nil {
		t.Fatalf("Leaderboard() error = %v", err)
	}
	if len(leaderboard.Entries) != 0 {
		t.Errorf("leaderboard entries with one match = %+v, want none before 5 matches", leaderboard.Entries)
	}

	// Engagement jobs award XP and achievements idempotently.
	if err := engagementService.ProcessMatchValid(ctx, match.ID); err != nil {
		t.Fatalf("ProcessMatchValid() error = %v", err)
	}
	if err := engagementService.ProcessConfirmation(ctx, match.ID, memberID); err != nil {
		t.Fatalf("ProcessConfirmation() error = %v", err)
	}
	if err := engagementService.ProcessMatchValid(ctx, match.ID); err != nil {
		t.Fatalf("ProcessMatchValid(replay) error = %v", err)
	}
	if err := engagementService.ProcessConfirmation(ctx, match.ID, memberID); err != nil {
		t.Fatalf("ProcessConfirmation(replay) error = %v", err)
	}
	ownerXP, err := engagementService.XP(ctx, ownerID)
	if err != nil {
		t.Fatalf("XP(owner) error = %v", err)
	}
	memberXP, err := engagementService.XP(ctx, memberID)
	if err != nil {
		t.Fatalf("XP(member) error = %v", err)
	}
	if ownerXP.Total != 65 || memberXP.Total != 37 {
		t.Errorf("xp totals = owner %d member %d, want 65/37", ownerXP.Total, memberXP.Total)
	}
	if ownerXP.Level != 1 || ownerXP.NextLevelAt != 100 || ownerXP.Progress != 65 || ownerXP.LevelSpan != 100 {
		t.Errorf("owner xp progression = %+v", ownerXP)
	}
	if got := rowCount(`SELECT count(*) FROM achievements WHERE active`); got != 5 {
		t.Errorf("seeded achievements = %d, want 5", got)
	}
	if got := rowCount(`SELECT count(*) FROM user_achievements WHERE user_id = $1`, ownerID); got != 2 {
		t.Errorf("owner achievements = %d, want 2", got)
	}
	if got := rowCount(`SELECT count(*) FROM notifications WHERE user_id = $1 AND type = 'achievement_unlocked' AND channel = 'in_app'`, ownerID); got != 2 {
		t.Errorf("owner achievement notifications = %d, want 2", got)
	}
	// Recent gains derive match_id from source_key with compact ledger rows.
	var recentMatchID uuid.UUID
	if err := pool.QueryRow(ctx, `
		SELECT source_key::uuid FROM xp_ledger
		WHERE user_id = $1 AND source_type = 'valid_match'
		LIMIT 1
	`, ownerID).Scan(&recentMatchID); err != nil || recentMatchID != match.ID {
		t.Errorf("ledger valid_match source_key = %v, %v; want %v", recentMatchID, err, match.ID)
	}
	ownerBox, err := engagementService.XP(ctx, ownerID)
	if err != nil || len(ownerBox.Recent) == 0 || ownerBox.Recent[0].SourceType == "" {
		t.Errorf("recent xp gains = %+v, %v", ownerBox.Recent, err)
	}

	ownerAchievements, err := engagementService.Achievements(ctx, ownerID)
	if err != nil || len(ownerAchievements.Achievements) != 5 {
		t.Fatalf("Achievements(owner) = %+v, %v", ownerAchievements, err)
	}
	for _, item := range ownerAchievements.Achievements {
		if item.Code == "regular" && (item.Unlocked || item.Progress != 1) {
			t.Errorf("regular achievement = %+v, want locked progress 1", item)
		}
	}
	ownerProfile, err := engagementService.Profile(ctx, ownerID, ownerID)
	if err != nil || !ownerProfile.IsOwner || len(ownerProfile.Achievements) != 5 {
		t.Errorf("Profile(owner) = %+v, %v", ownerProfile, err)
	}
	memberPreview, err := engagementService.Profile(ctx, memberID, ownerID)
	if err != nil || memberPreview.IsOwner || len(memberPreview.Achievements) != 2 {
		t.Errorf("Profile(member sees owner) = %+v, %v", memberPreview, err)
	}
	outsiderID := uuid.New()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Outsider')`, outsiderID)
	if _, err := engagementService.Profile(ctx, outsiderID, ownerID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Profile(outsider) error = %v, want ErrNotFound", err)
	}

	rivalries, err := engagementService.Rivalries(ctx, ownerID, groupID, "foosball", "singles")
	if err != nil {
		t.Fatalf("Rivalries() error = %v", err)
	}
	if len(rivalries.Rivals) != 1 || rivalries.Rivals[0].UserID != memberID || rivalries.Rivals[0].Meetings != 1 || rivalries.Rivals[0].Wins != 1 {
		t.Errorf("rivalries = %+v", rivalries)
	}
	streak, err := engagementService.Streak(ctx, ownerID)
	if err != nil {
		t.Fatalf("Streak() error = %v", err)
	}
	if !streak.CurrentWeekHasMatch || streak.CurrentStreak != 1 || streak.LongestStreak != 1 || streak.AtRisk {
		t.Errorf("streak = %+v", streak)
	}
	recap, err := engagementService.Recap(ctx, ownerID, "")
	if err != nil {
		t.Fatalf("Recap() error = %v", err)
	}
	if !recap.HasMatches || recap.Matches != 1 || recap.Wins != 1 || recap.Losses != 0 ||
		len(recap.RatingDeltas) != 1 || recap.RatingDeltas[0].Delta != 20 ||
		recap.BestWin == nil || recap.BestWin.RatingDelta != 20 || recap.XPEarned != 65 {
		t.Errorf("recap = %+v", recap)
	}
	// Recap membership and ratings follow valid_at, not submitted_at.
	oldSubmission := time.Now().UTC().AddDate(0, 0, -8)
	execOK(t, pool, `UPDATE matches SET submitted_at = $2 WHERE id = $1`, match.ID, oldSubmission)
	recap, err = engagementService.Recap(ctx, ownerID, "")
	if err != nil {
		t.Fatalf("Recap(after old submitted_at) error = %v", err)
	}
	if !recap.HasMatches || recap.Matches != 1 || recap.Wins != 1 || len(recap.RatingDeltas) != 1 {
		t.Errorf("recap by valid_at = %+v", recap)
	}
	oldWeekRecap, err := engagementService.Recap(ctx, ownerID, oldSubmission.Format("2006-01-02"))
	if err != nil {
		t.Fatalf("Recap(old submission week) error = %v", err)
	}
	if oldWeekRecap.HasMatches || oldWeekRecap.Matches != 0 {
		t.Errorf("recap old submission week = %+v, want no matches", oldWeekRecap)
	}
	notifications, err := engagementService.ListNotifications(ctx, ownerID, 10)
	if err != nil || len(notifications.Notifications) != 3 || notifications.UnreadCount != 3 {
		t.Fatalf("ListNotifications() = %+v, %v; want 3 unread", notifications, err)
	}
	foundConfirmedLink := false
	for _, notification := range notifications.Notifications {
		switch notification.Type {
		case matchessvc.NotificationResultConfirmed:
			if notification.Link != "/matches/"+match.ID.String() {
				t.Fatalf("confirmed notification link = %q", notification.Link)
			}
			foundConfirmedLink = true
		case "achievement_unlocked":
			if notification.Link != "/profile#achievements" {
				t.Fatalf("achievement notification link = %q", notification.Link)
			}
		}
	}
	if !foundConfirmedLink {
		t.Fatal("owner notifications missing result_confirmed")
	}
	if err := engagementService.MarkNotificationRead(ctx, ownerID, notifications.Notifications[0].ID); err != nil {
		t.Fatalf("MarkNotificationRead() error = %v", err)
	}
	notifications, err = engagementService.ListNotifications(ctx, ownerID, 10)
	if err != nil || notifications.UnreadCount != 2 {
		t.Fatalf("ListNotifications(after read) = %+v, %v; want 2 unread", notifications, err)
	}

	// Agreed results are immutable: no disputes, edits or resolutions after
	// confirmation.
	if _, err := matchesService.Dispute(ctx, memberID, match.ID, matchessvc.DisputeInput{Reason: "late"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Dispute(agreed) error = %v, want ErrConflict", err)
	}
	if _, err := matchesService.Edit(ctx, ownerID, match.ID, matchessvc.EditInput{State: strPtr(matchessvc.StateVoided)}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Edit(agreed) error = %v, want ErrConflict", err)
	}
	if _, err := matchesService.Resolve(ctx, ownerID, match.ID, matchessvc.ResolveInput{Resolution: "voided"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(agreed) error = %v, want ErrConflict", err)
	}

	// Friendly matches skip rating changes but count fully for engagement.
	friendly, err := matchesService.CreateGroupMatch(ctx, ownerID, groupID, matchessvc.CreateInput{
		Sport: matchessvc.SportTableTennis, Format: matchessvc.FormatSingles, Friendly: true,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch(friendly) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM group_rating_seeds WHERE group_id = $1 AND sport = 'table_tennis'`, groupID); got != 0 {
		t.Errorf("friendly captured rating seeds = %d, want 0", got)
	}
	if _, err := matchesService.Join(ctx, memberID, friendly.ID, matchessvc.SideB); err != nil {
		t.Fatalf("Join(friendly) error = %v", err)
	}
	execOK(t, pool, `UPDATE matches SET created_at = now() - interval '3 minutes' WHERE id = $1`, friendly.ID)
	execOK(t, pool, `UPDATE match_participants SET accepted_at = now() - interval '3 minutes' WHERE match_id = $1`, friendly.ID)
	if _, err := matchesService.SubmitResult(ctx, ownerID, friendly.ID, matchessvc.ResultInput{Final: []int{11, 9}}); err != nil {
		t.Fatalf("SubmitResult(friendly) error = %v", err)
	}
	ratingJobsBefore := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_apply'`)
	if _, err := matchesService.Confirm(ctx, memberID, friendly.ID); err != nil {
		t.Fatalf("Confirm(friendly) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_apply'`); got != ratingJobsBefore {
		t.Errorf("friendly enqueued rating apply: before %d after %d", ratingJobsBefore, got)
	}
	if err := ratingsService.Apply(ctx, friendly.ID); err != nil {
		t.Fatalf("Apply(friendly) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM rating_snapshots WHERE group_id = $1 AND sport = 'table_tennis'`, groupID); got != 0 {
		t.Errorf("friendly produced %d rating snapshots, want 0", got)
	}
	if err := engagementService.ProcessMatchValid(ctx, friendly.ID); err != nil {
		t.Fatalf("ProcessMatchValid(friendly) error = %v", err)
	}
	if err := engagementService.ProcessConfirmation(ctx, friendly.ID, memberID); err != nil {
		t.Fatalf("ProcessConfirmation(friendly) error = %v", err)
	}
	if xp, err := engagementService.XP(ctx, ownerID); err != nil || xp.Total != 80 {
		t.Errorf("owner xp after friendly = %+v, %v; want 80", xp, err)
	}
	if xp, err := engagementService.XP(ctx, memberID); err != nil || xp.Total != 49 {
		t.Errorf("member xp after friendly = %+v, %v; want 49", xp, err)
	}
	ttRivalries, err := engagementService.Rivalries(ctx, ownerID, groupID, "table_tennis", "singles")
	if err != nil || len(ttRivalries.Rivals) != 1 || ttRivalries.Rivals[0].UserID != memberID {
		t.Errorf("friendly rivalries = %+v, %v", ttRivalries, err)
	}
}

func TestDisputeResolutionAndImmutableResults(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "last")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	ownerID, memberID := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{ownerID, memberID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Player')`, id)
	}
	groupID := uuid.New()
	rawSettings, _ := json.Marshal(groups.DefaultSettings())
	execOK(t, pool, `INSERT INTO groups (id, created_by, name, settings) VALUES ($1, $2, 'Demo Group', $3::jsonb)`, groupID, ownerID, string(rawSettings))
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $3, 'owner'), ($2, $3, 'member')`, ownerID, memberID, groupID)

	rowCount := func(query string, args ...any) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			t.Fatalf("count query failed: %v\nquery: %s", err, query)
		}
		return count
	}
	matchesStore := store.NewMatchesStore(pool)
	matchesService := matchessvc.NewService(matchesStore, policy.NewPolicyService(), groups.NewRules(), newLiveValkeyBroker(t), nil, matchessvc.Timings{}, nil)
	ratingsService := ratingssvc.NewService(store.NewRatingsStore(pool))

	pendingMatch := func(sport, format string) matchessvc.MatchDetail {
		t.Helper()
		detail, err := matchesService.CreateGroupMatch(ctx, ownerID, groupID, matchessvc.CreateInput{Sport: sport, Format: format})
		if err != nil {
			t.Fatalf("CreateGroupMatch() error = %v", err)
		}
		if _, err := matchesService.Join(ctx, memberID, detail.ID, matchessvc.SideB); err != nil {
			t.Fatalf("Join() error = %v", err)
		}
		execOK(t, pool, `UPDATE matches SET created_at = now() - interval '3 minutes' WHERE id = $1`, detail.ID)
		execOK(t, pool, `UPDATE match_participants SET accepted_at = now() - interval '3 minutes' WHERE match_id = $1`, detail.ID)
		final := []int{10, 7}
		if sport == matchessvc.SportTableTennis {
			final = []int{11, 7}
		}
		if _, err := matchesService.SubmitResult(ctx, ownerID, detail.ID, matchessvc.ResultInput{Final: final}); err != nil {
			t.Fatalf("SubmitResult() error = %v", err)
		}
		return detail
	}

	// Disputed match edited by admin then resolved valid; approval applies the
	// edited score once and makes the result terminal.
	disputed := pendingMatch(matchessvc.SportFoosball, matchessvc.FormatSingles)
	dispute, err := matchesService.Dispute(ctx, memberID, disputed.ID, matchessvc.DisputeInput{Reason: "score was 9-7"})
	if err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	if dispute.Match.State != matchessvc.StateDisputed || dispute.Dispute.Status != matchessvc.DisputeStatusOpen {
		t.Errorf("dispute = %+v", dispute)
	}
	if err := ratingsService.Apply(ctx, disputed.ID); err != nil {
		t.Fatalf("Apply(disputed) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM rating_snapshots WHERE group_id = $1`, groupID); got != 0 {
		t.Errorf("disputed snapshots = %d, want 0", got)
	}
	if _, err := matchesService.Edit(ctx, ownerID, disputed.ID, matchessvc.EditInput{
		Score: &matchessvc.ResultInput{Final: []int{7, 10}},
	}); err != nil {
		t.Fatalf("Edit(disputed score) error = %v", err)
	}
	if loaded, err := matchesService.Get(ctx, ownerID, disputed.ID); err != nil || loaded.State != matchessvc.StateDisputed || loaded.Score == nil || loaded.Score.Final[1] != 10 {
		t.Fatalf("disputed match after score edit = %+v, %v", loaded, err)
	}
	resolved, err := matchesService.Resolve(ctx, ownerID, disputed.ID, matchessvc.ResolveInput{Resolution: "valid"})
	if err != nil || resolved.Match.State != matchessvc.StateValid {
		t.Fatalf("Resolve(valid) = %+v, %v", resolved, err)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_apply' AND payload->>'match_id' = $1`, disputed.ID.String()); got != 1 {
		t.Errorf("rating_apply jobs after resolve = %d, want 1", got)
	}
	if err := ratingsService.Apply(ctx, disputed.ID); err != nil {
		t.Fatalf("Apply(resolved) error = %v", err)
	}
	var ownerRating, memberRating int
	if err := pool.QueryRow(ctx, `SELECT rating FROM rating_snapshots WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'`, ownerID, groupID).Scan(&ownerRating); err != nil {
		t.Fatalf("query owner rating: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT rating FROM rating_snapshots WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'`, memberID, groupID).Scan(&memberRating); err != nil {
		t.Fatalf("query member rating: %v", err)
	}
	if ownerRating != 980 || memberRating != 1020 {
		t.Errorf("ratings after admin edit/valid = %d/%d, want 980/1020", ownerRating, memberRating)
	}
	if _, err := matchesService.Resolve(ctx, ownerID, disputed.ID, matchessvc.ResolveInput{Resolution: "voided"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(agreed) error = %v, want ErrConflict", err)
	}
	if _, err := matchesService.Edit(ctx, ownerID, disputed.ID, matchessvc.EditInput{State: strPtr(matchessvc.StateVoided)}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Edit(agreed) error = %v, want ErrConflict", err)
	}
	if _, err := matchesService.Dispute(ctx, memberID, disputed.ID, matchessvc.DisputeInput{Reason: "late"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Dispute(agreed) error = %v, want ErrConflict", err)
	}

	// Resolving a disputed match as voided is terminal and never rated.
	voided := pendingMatch(matchessvc.SportTableTennis, matchessvc.FormatSingles)
	if _, err := matchesService.Dispute(ctx, memberID, voided.ID, matchessvc.DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute(void) error = %v", err)
	}
	response, err := matchesService.Resolve(ctx, ownerID, voided.ID, matchessvc.ResolveInput{Resolution: "voided"})
	if err != nil || response.Match.State != matchessvc.StateVoided {
		t.Fatalf("Resolve(voided) = %+v, %v", response, err)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_apply' AND payload->>'match_id' = $1`, voided.ID.String()); got != 0 {
		t.Errorf("voided match rating jobs = %d, want 0", got)
	}
	if err := ratingsService.Apply(ctx, voided.ID); err != nil {
		t.Fatalf("Apply(voided) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM rating_snapshots WHERE group_id = $1 AND sport = 'table_tennis'`, groupID); got != 0 {
		t.Errorf("voided snapshots = %d, want 0", got)
	}
	if _, err := matchesService.Resolve(ctx, ownerID, voided.ID, matchessvc.ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(voided) error = %v, want ErrConflict", err)
	}

	// Admin edit can finalize a pending result directly; it becomes terminal.
	edited := pendingMatch(matchessvc.SportFoosball, matchessvc.FormatSingles)
	if _, err := matchesService.Edit(ctx, ownerID, edited.ID, matchessvc.EditInput{State: strPtr(matchessvc.StateValid)}); err != nil {
		t.Fatalf("Edit(pending valid) error = %v", err)
	}
	if _, err := matchesService.Edit(ctx, ownerID, edited.ID, matchessvc.EditInput{State: strPtr(matchessvc.StateVoided)}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Edit(agreed) error = %v, want ErrConflict", err)
	}
}

func TestGroupSeedingUsesExistingGroupRatings(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "last")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	userID := uuid.New()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Seed Player')`, userID)
	oldGroup, otherGroup, newGroup := uuid.New(), uuid.New(), uuid.New()
	execOK(t, pool, `
		INSERT INTO groups (id, created_by, name) VALUES
			($1, $4, 'Old'), ($2, $4, 'Other'), ($3, $4, 'New')
	`, oldGroup, otherGroup, newGroup, userID)
	execOK(t, pool, `
		INSERT INTO memberships (user_id, group_id, role) VALUES
			($1, $2, 'owner'), ($1, $3, 'owner'), ($1, $4, 'owner')
	`, userID, oldGroup, otherGroup, newGroup)

	// Match-weighted reference is (1200*1 + 1100*3)/4 = 1125;
	// seed = round(1000 + 0.75*(1125-1000)) = 1094.
	execOK(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating, matches_played) VALUES
			($1, $2, $3, 'foosball', 'singles', 1200, 1),
			($4, $2, $5, 'foosball', 'singles', 1100, 3)
	`, uuid.New(), userID, oldGroup, uuid.New(), otherGroup)

	matchesService := matchessvc.NewService(
		store.NewMatchesStore(pool), policy.NewPolicyService(), groups.NewRules(),
		newLiveValkeyBroker(t), nil, matchessvc.Timings{}, nil,
	)
	if _, err := matchesService.CreateGroupMatch(ctx, userID, newGroup, matchessvc.CreateInput{
		Sport: matchessvc.SportFoosball, Format: matchessvc.FormatSingles,
	}); err != nil {
		t.Fatalf("CreateGroupMatch(new group) error = %v", err)
	}
	var seed int
	if err := pool.QueryRow(ctx, `
		SELECT seed FROM group_rating_seeds
		WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'
	`, userID, newGroup).Scan(&seed); err != nil {
		t.Fatalf("query captured seed: %v", err)
	}
	if seed != 1094 {
		t.Errorf("captured seed = %d, want 1094", seed)
	}

	// Later changes to existing ratings do not recompute the immutable seed.
	execOK(t, pool, `UPDATE rating_snapshots SET rating = 1600 WHERE user_id = $1`, userID)
	if _, err := matchesService.CreateGroupMatch(ctx, userID, newGroup, matchessvc.CreateInput{
		Sport: matchessvc.SportFoosball, Format: matchessvc.FormatSingles,
	}); err != nil {
		t.Fatalf("CreateGroupMatch(immutable seed) error = %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT seed FROM group_rating_seeds
		WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'
	`, userID, newGroup).Scan(&seed); err != nil || seed != 1094 {
		t.Errorf("seed after later rating changes = %d, %v; want 1094", seed, err)
	}

	// No prior rating for the sport falls back to 1000.
	if _, err := matchesService.CreateGroupMatch(ctx, userID, newGroup, matchessvc.CreateInput{
		Sport: matchessvc.SportTableTennis, Format: matchessvc.FormatSingles,
	}); err != nil {
		t.Fatalf("CreateGroupMatch(table tennis) error = %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT seed FROM group_rating_seeds
		WHERE user_id = $1 AND group_id = $2 AND sport = 'table_tennis' AND format = 'singles'
	`, userID, newGroup).Scan(&seed); err != nil || seed != 1000 {
		t.Errorf("default seed = %d, %v; want 1000", seed, err)
	}
}

func TestMatchLifecycleAndJobsStore(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "last")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	ownerID, memberID := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{ownerID, memberID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Player')`, id)
	}
	groupID := uuid.New()
	rawSettings, _ := json.Marshal(groups.DefaultSettings())
	execOK(t, pool, `INSERT INTO groups (id, created_by, name, settings) VALUES ($1, $2, 'Demo Group', $3::jsonb)`, groupID, ownerID, string(rawSettings))
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $3, 'owner'), ($2, $3, 'member')`, ownerID, memberID, groupID)

	rowCount := func(query string, args ...any) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			t.Fatalf("count query failed: %v\nquery: %s", err, query)
		}
		return count
	}

	matchesStore := store.NewMatchesStore(pool)
	jobsStore := store.NewJobsStore(pool)
	engagementStore := store.NewEngagementStore(pool)
	execOK(t, pool, `DELETE FROM jobs`)
	now := time.Now().UTC().Truncate(time.Second)

	openID := uuid.New()
	openMatch := matchessvc.Match{
		ID: openID, GroupID: groupID, CreatedBy: ownerID,
		Sport: matchessvc.SportFoosball, Format: matchessvc.FormatSingles,
		State: matchessvc.StateOpen, BestOf: 1, CreatedAt: now,
		ReminderAt: now.Add(time.Hour), ExpiryAt: now.Add(2 * time.Hour),
	}
	createdEvent := matchessvc.Event{ID: uuid.New(), Type: "created", ActorID: &ownerID, Data: json.RawMessage(`{}`), CreatedAt: now}
	if err := matchesStore.CreateMatch(ctx, openMatch, matchessvc.Participant{UserID: ownerID, Side: matchessvc.SideA, AcceptedAt: &now}, createdEvent); err != nil {
		t.Fatalf("CreateMatch(open) error = %v", err)
	}
	openJoin, err := matchesStore.JoinMatch(ctx, matchessvc.JoinInput{
		MatchID: openID, UserID: memberID, Side: matchessvc.SideB, AcceptedAt: now, EventID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("JoinMatch(open) error = %v", err)
	}
	assertMutationResult(t, openJoin, true, 2, matchessvc.StateOpen)
	if _, ok, err := jobsStore.ClaimJob(ctx, "worker", now); err != nil || ok {
		t.Fatalf("ClaimJob(before due) = %v, %v; want false", ok, err)
	}
	if err := matchesStore.RemindOpenMatch(ctx, openID, now.Add(time.Hour)); err != nil {
		t.Fatalf("RemindOpenMatch() error = %v", err)
	}
	if err := matchesStore.RemindOpenMatch(ctx, openID, now.Add(time.Hour)); err != nil {
		t.Fatalf("RemindOpenMatch(replay) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM notifications WHERE match_id = $1 AND type = 'match_reminder'`, openID); got != 2 {
		t.Errorf("reminder notifications = %d, want 2 (one per participant, no duplicate)", got)
	}
	reminderJob, ok, err := jobsStore.ClaimJob(ctx, "worker", now.Add(time.Hour))
	if err != nil || !ok || reminderJob.Kind != "match_reminder" {
		t.Fatalf("ClaimJob(reminder) = %+v, %v, %v", reminderJob, ok, err)
	}
	if err := jobsStore.CompleteJob(ctx, reminderJob.ID, "worker", now.Add(time.Hour)); err != nil {
		t.Fatalf("CompleteJob(reminder) error = %v", err)
	}
	openExpired, err := matchesStore.ExpireMatch(ctx, openID, now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("ExpireMatch() error = %v", err)
	}
	assertMutationResult(t, openExpired, true, 3, matchessvc.StateExpired)
	openExpiredRetry, err := matchesStore.ExpireMatch(ctx, openID, now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("ExpireMatch(replay) error = %v", err)
	}
	assertMutationResult(t, openExpiredRetry, false, 3, matchessvc.StateExpired)
	if loaded, err := matchesStore.GetMatch(ctx, openID); err != nil || loaded.State != matchessvc.StateExpired || loaded.Revision != 3 {
		t.Errorf("expired match = %+v, %v; want revision 3 expired", loaded, err)
	}
	if got := rowCount(`SELECT count(*) FROM match_events WHERE match_id = $1 AND type = 'expired'`, openID); got != 1 {
		t.Errorf("expired events = %d, want 1", got)
	}
	expiryJob, ok, err := jobsStore.ClaimJob(ctx, "worker", now.Add(2*time.Hour))
	if err != nil || !ok || expiryJob.Kind != "match_expiry" {
		t.Fatalf("ClaimJob(expiry) = %+v, %v, %v", expiryJob, ok, err)
	}
	if err := jobsStore.CompleteJob(ctx, expiryJob.ID, "worker", now.Add(2*time.Hour)); err != nil {
		t.Fatalf("CompleteJob(expiry) error = %v", err)
	}

	autoID := uuid.New()
	autoMatch := matchessvc.Match{
		ID: autoID, GroupID: groupID, CreatedBy: ownerID,
		Sport: matchessvc.SportFoosball, Format: matchessvc.FormatSingles,
		State: matchessvc.StateOpen, BestOf: 1, CreatedAt: now,
	}
	autoCreatedEvent := createdEvent
	autoCreatedEvent.ID = uuid.New()
	if err := matchesStore.CreateMatch(ctx, autoMatch, matchessvc.Participant{UserID: ownerID, Side: matchessvc.SideA, AcceptedAt: &now}, autoCreatedEvent); err != nil {
		t.Fatalf("CreateMatch(auto) error = %v", err)
	}
	autoJoin, err := matchesStore.JoinMatch(ctx, matchessvc.JoinInput{
		MatchID: autoID, UserID: memberID, Side: matchessvc.SideB, AcceptedAt: now, EventID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("JoinMatch(auto) error = %v", err)
	}
	assertMutationResult(t, autoJoin, true, 2, matchessvc.StateOpen)
	submittedAt := now.Add(2 * time.Minute)
	autoPending, err := matchesStore.MarkResultPending(ctx, matchessvc.ResultTransition{
		MatchID: autoID, UserID: ownerID, Score: matchessvc.Score{Final: []int{10, 7}},
		SubmittedAt: submittedAt, EventID: uuid.New(), AutoValidateAt: now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("MarkResultPending() error = %v", err)
	}
	assertMutationResult(t, autoPending, true, 3, matchessvc.StatePending)
	if times, err := engagementStore.ListPlayerMatchTimes(ctx, ownerID); err != nil || len(times) != 1 || !times[0].Equal(submittedAt) {
		t.Errorf("pending match streak times = %v, %v; want %v", times, err, submittedAt)
	}
	resultJob, ok, err := jobsStore.ClaimJob(ctx, "worker", now.Add(24*time.Hour))
	if err != nil || !ok || resultJob.Kind != "result_auto_validate" {
		t.Fatalf("ClaimJob(auto validate) = %+v, %v, %v", resultJob, ok, err)
	}
	if err := jobsStore.CompleteJob(ctx, resultJob.ID, "worker", now.Add(24*time.Hour)); err != nil {
		t.Fatalf("CompleteJob(auto validate) error = %v", err)
	}
	autoAt := now.Add(24 * time.Hour)
	autoValidated, err := matchesStore.AutoValidateMatch(ctx, autoID, autoAt)
	if err != nil {
		t.Fatalf("AutoValidateMatch() error = %v", err)
	}
	assertMutationResult(t, autoValidated, true, 4, matchessvc.StateValid)
	autoRetry, err := matchesStore.AutoValidateMatch(ctx, autoID, autoAt)
	if err != nil {
		t.Fatalf("AutoValidateMatch(replay) error = %v", err)
	}
	assertMutationResult(t, autoRetry, false, 4, matchessvc.StateValid)
	loaded, err := matchesStore.GetMatch(ctx, autoID)
	if err != nil || loaded.State != matchessvc.StateValid || loaded.Revision != 4 || loaded.ConfirmedBy != nil || loaded.ValidAt == nil {
		t.Errorf("auto-validated match = %+v, %v; want revision 4 valid", loaded, err)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_apply' AND payload->>'match_id' = $1`, autoID.String()); got != 1 {
		t.Errorf("auto rating jobs = %d, want 1", got)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'engagement_match_valid' AND payload->>'match_id' = $1`, autoID.String()); got != 1 {
		t.Errorf("auto engagement jobs = %d, want 1", got)
	}
	if got := rowCount(`SELECT count(*) FROM match_events WHERE match_id = $1 AND type = 'auto_validated'`, autoID); got != 1 {
		t.Errorf("auto_validated events = %d, want 1", got)
	}

	// Disputed pending results do not auto-validate; a stale auto-validation
	// attempt is a no-op.
	disputedID := uuid.New()
	disputedMatch := autoMatch
	disputedMatch.ID = disputedID
	disputedCreated := createdEvent
	disputedCreated.ID = uuid.New()
	if err := matchesStore.CreateMatch(ctx, disputedMatch, matchessvc.Participant{UserID: ownerID, Side: matchessvc.SideA, AcceptedAt: &now}, disputedCreated); err != nil {
		t.Fatalf("CreateMatch(disputed) error = %v", err)
	}
	disputedJoin, err := matchesStore.JoinMatch(ctx, matchessvc.JoinInput{
		MatchID: disputedID, UserID: memberID, Side: matchessvc.SideB, AcceptedAt: now, EventID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("JoinMatch(disputed) error = %v", err)
	}
	assertMutationResult(t, disputedJoin, true, 2, matchessvc.StateOpen)
	disputedPending, err := matchesStore.MarkResultPending(ctx, matchessvc.ResultTransition{
		MatchID: disputedID, UserID: ownerID, Score: matchessvc.Score{Final: []int{10, 7}},
		SubmittedAt: submittedAt.Add(time.Minute), EventID: uuid.New(), AutoValidateAt: now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("MarkResultPending(disputed) error = %v", err)
	}
	assertMutationResult(t, disputedPending, true, 3, matchessvc.StatePending)
	_, disputeCreated, err := matchesStore.CreateDispute(ctx, matchessvc.DisputeTransition{
		MatchID: disputedID, UserID: memberID, Reason: "wrong", CreatedAt: autoAt, EventID: uuid.New(), DisputeID: uuid.New(),
	})
	if err != nil {
		t.Fatalf("CreateDispute() error = %v", err)
	}
	assertMutationResult(t, disputeCreated, true, 4, matchessvc.StateDisputed)
	disputedAuto, err := matchesStore.AutoValidateMatch(ctx, disputedID, autoAt)
	if err != nil {
		t.Fatalf("AutoValidateMatch(disputed) error = %v", err)
	}
	assertMutationResult(t, disputedAuto, false, 4, matchessvc.StateDisputed)
	if loaded, err := matchesStore.GetMatch(ctx, disputedID); err != nil || loaded.State != matchessvc.StateDisputed || loaded.Revision != 4 {
		t.Errorf("disputed auto-validate result = %+v, %v; want revision 4 disputed", loaded, err)
	}
	if times, err := engagementStore.ListPlayerMatchTimes(ctx, ownerID); err != nil || len(times) != 2 ||
		!times[0].Equal(submittedAt) || !times[1].Equal(submittedAt.Add(time.Minute)) {
		t.Errorf("disputed match streak times = %v, %v; want %v and %v", times, err, submittedAt, submittedAt.Add(time.Minute))
	}

	// The auto-validation jobs are claimable and completable in due order.
	claimedKinds := map[string]bool{}
	for {
		job, ok, err := jobsStore.ClaimJob(ctx, "worker", autoAt)
		if err != nil {
			t.Fatalf("ClaimJob(auto) error = %v", err)
		}
		if !ok {
			break
		}
		claimedKinds[job.Kind] = true
		if err := jobsStore.CompleteJob(ctx, job.ID, "worker", autoAt); err != nil {
			t.Fatalf("CompleteJob(auto) error = %v", err)
		}
	}
	if !claimedKinds["rating_apply"] || !claimedKinds["engagement_match_valid"] {
		t.Errorf("claimed auto jobs = %v, want rating_apply and engagement_match_valid", claimedKinds)
	}

	// Stale running jobs are requeued and retried with incremented attempts.
	staleID := uuid.New()
	execOK(t, pool, `
		INSERT INTO jobs (id, kind, payload, dedupe_key, run_at)
		VALUES ($1, 'match_expiry', '{"match_id":"lifecycle-stale"}'::jsonb, 'lifecycle-stale', $2)
	`, staleID, autoAt.Add(-time.Minute))
	staleJob, ok, err := jobsStore.ClaimJob(ctx, "worker", autoAt)
	if err != nil || !ok || staleJob.ID != staleID || staleJob.Attempts != 1 {
		t.Fatalf("ClaimJob(stale) = %+v, %v, %v", staleJob, ok, err)
	}
	if err := jobsStore.CompleteJob(ctx, staleJob.ID, "worker2", autoAt); !errors.Is(err, scheduling.ErrJobLeaseLost) {
		t.Errorf("CompleteJob(wrong worker) error = %v, want ErrJobLeaseLost", err)
	}
	if err := jobsStore.FailJob(ctx, staleJob.ID, "worker2", autoAt, nil, "wrong worker"); !errors.Is(err, scheduling.ErrJobLeaseLost) {
		t.Errorf("FailJob(wrong worker) error = %v, want ErrJobLeaseLost", err)
	}
	if err := jobsStore.RequeueStale(ctx, autoAt.Add(10*time.Minute), 5*time.Minute, 10); err != nil {
		t.Fatalf("RequeueStale() error = %v", err)
	}
	reclaimed, ok, err := jobsStore.ClaimJob(ctx, "worker2", autoAt.Add(10*time.Minute))
	if err != nil || !ok || reclaimed.ID != staleJob.ID || reclaimed.Attempts != staleJob.Attempts+1 {
		t.Errorf("reclaimed job = %+v, %v, %v; want id %v attempts %d", reclaimed, ok, err, staleJob.ID, staleJob.Attempts+1)
	}
	if err := jobsStore.CompleteJob(ctx, reclaimed.ID, "worker", autoAt.Add(10*time.Minute)); !errors.Is(err, scheduling.ErrJobLeaseLost) {
		t.Errorf("CompleteJob(previous owner) error = %v, want ErrJobLeaseLost", err)
	}
	if err := jobsStore.CompleteJob(ctx, reclaimed.ID, "worker2", autoAt.Add(10*time.Minute)); err != nil {
		t.Fatalf("CompleteJob(new owner) error = %v", err)
	}

	// Exhausted stale jobs fail permanently using the configured attempt limit.
	exhaustedID := uuid.New()
	execOK(t, pool, `
		INSERT INTO jobs (id, kind, payload, dedupe_key, run_at)
		VALUES ($1, 'match_expiry', '{"match_id":"lifecycle-exhausted"}'::jsonb, 'lifecycle-exhausted', $2)
	`, exhaustedID, autoAt.Add(-2*time.Minute))
	if _, ok, err := jobsStore.ClaimJob(ctx, "worker-exhausted", autoAt.Add(-time.Minute)); err != nil || !ok {
		t.Fatalf("ClaimJob(exhausted) = %v, %v", ok, err)
	}
	if err := jobsStore.RequeueStale(ctx, autoAt.Add(10*time.Minute), 5*time.Minute, 1); err != nil {
		t.Fatalf("RequeueStale(exhausted) error = %v", err)
	}
	var exhaustedStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM jobs WHERE id = $1`, exhaustedID).Scan(&exhaustedStatus); err != nil || exhaustedStatus != "failed" {
		t.Errorf("exhausted job status = %q, %v; want failed", exhaustedStatus, err)
	}
	if err := jobsStore.FailJob(ctx, exhaustedID, "worker-exhausted", autoAt.Add(10*time.Minute), nil, "late"); !errors.Is(err, scheduling.ErrJobLeaseLost) {
		t.Errorf("FailJob(exhausted) error = %v, want ErrJobLeaseLost", err)
	}
}

func TestLeaderboardQueryAndMembership(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "last")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	alice, bob := uuid.New(), uuid.New()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Alice'), ($2, 'Bob')`, alice, bob)
	groupID := uuid.New()
	rawSettings, _ := json.Marshal(groups.DefaultSettings())
	execOK(t, pool, `INSERT INTO groups (id, created_by, name, settings) VALUES ($1, $2, 'Demo Group', $3::jsonb)`, groupID, alice, string(rawSettings))
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $3, 'owner'), ($2, $3, 'member')`, alice, bob, groupID)

	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	insertMatch := func(index int, final [2]int, friendly bool, state string) uuid.UUID {
		id := uuid.New()
		at := base.Add(time.Duration(index) * time.Hour)
		score, _ := json.Marshal(matchessvc.Score{Final: []int{final[0], final[1]}})
		execOK(t, pool, `
			INSERT INTO matches (
				id, group_id, created_by, submitted_by, sport, format, state, best_of,
				score, submitted_at, valid_at, friendly, created_at
			) VALUES ($1, $2, $3, $3, 'foosball', 'singles', $4, 1, $5::jsonb, $6, $6, $7, $6)
		`, id, groupID, alice, state, string(score), at, friendly)
		execOK(t, pool, `
			INSERT INTO match_participants (match_id, user_id, side, group_member_at_play)
			VALUES ($1, $2, 'A', true), ($1, $3, 'B', true)
		`, id, alice, bob)
		return id
	}
	// Five valid rated wins for Alice, then a friendly Bob win that must not
	// affect ratings, leaderboard count, or form.
	ratedID := uuid.Nil
	for i := 0; i < 5; i++ {
		id := insertMatch(i, [2]int{10, 5}, false, matchessvc.StateValid)
		if i == 0 {
			ratedID = id
		}
	}
	insertMatch(5, [2]int{5, 10}, true, matchessvc.StateValid)
	// A disputed unapplied result is also ignored by rating application.
	disputedID := insertMatch(6, [2]int{10, 5}, false, matchessvc.StateDisputed)

	ratingsService := ratingssvc.NewService(store.NewRatingsStore(pool))
	if err := ratingsService.Apply(ctx, ratedID); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	board, err := ratingsService.Leaderboard(ctx, alice, groupID, "foosball", "singles")
	if err != nil {
		t.Fatalf("Leaderboard() error = %v", err)
	}
	if len(board.Entries) != 2 {
		t.Fatalf("leaderboard entries = %+v, want 2", board.Entries)
	}
	if board.Entries[0].UserID != alice || board.Entries[0].Rank != 1 ||
		board.Entries[0].MatchesPlayed != 5 || board.Entries[0].Wins != 5 ||
		board.Entries[0].WinRate != 1 || board.Entries[0].RecentForm != "WWWWW" ||
		board.Entries[0].Rating <= 1000 {
		t.Errorf("alice entry = %+v", board.Entries[0])
	}
	if board.Entries[1].UserID != bob || board.Entries[1].Rank != 2 ||
		board.Entries[1].MatchesPlayed != 5 || board.Entries[1].Wins != 0 ||
		board.Entries[1].WinRate != 0 || board.Entries[1].RecentForm != "LLLLL" ||
		board.Entries[1].Rating >= 1000 {
		t.Errorf("bob entry = %+v", board.Entries[1])
	}
	// Friendly and disputed results were excluded.
	if got := rowCount(t, pool, `SELECT count(*) FROM rating_changes WHERE group_id = $1`, groupID); got != 10 {
		t.Errorf("rating changes = %d, want 10 (5 matches x 2 players)", got)
	}
	if err := ratingsService.Apply(ctx, disputedID); err != nil {
		t.Fatalf("Apply(disputed) error = %v", err)
	}
	if got := rowCount(t, pool, `SELECT count(*) FROM rating_changes WHERE group_id = $1`, groupID); got != 10 {
		t.Errorf("rating changes after disputed apply = %d, want 10", got)
	}

	// Removed members disappear from the leaderboard and lose group access.
	execOK(t, pool, `DELETE FROM memberships WHERE user_id = $1 AND group_id = $2`, bob, groupID)
	board, err = ratingsService.Leaderboard(ctx, alice, groupID, "foosball", "singles")
	if err != nil || len(board.Entries) != 1 || board.Entries[0].UserID != alice {
		t.Errorf("leaderboard after removal = %+v, %v", board, err)
	}
	if _, err := ratingsService.Leaderboard(ctx, bob, groupID, "foosball", "singles"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("removed member leaderboard error = %v, want ErrNotFound", err)
	}
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'member')`, bob, groupID)
	board, err = ratingsService.Leaderboard(ctx, alice, groupID, "foosball", "singles")
	if err != nil || len(board.Entries) != 2 {
		t.Errorf("leaderboard after rejoin = %+v, %v", board, err)
	}
}

func rowCount(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query failed: %v\nquery: %s", err, query)
	}
	return count
}

func strPtr(value string) *string { return &value }
