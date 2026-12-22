package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	engagementsvc "github.com/adrinand/tabclash-api/internal/service/engagement"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	matchessvc "github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	ratingssvc "github.com/adrinand/tabclash-api/internal/service/ratings"
	"github.com/adrinand/tabclash-api/internal/store"
)

func TestMVP1GroupOnlyEngagementFlow(t *testing.T) {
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
			($1, $3, 'owner'),
			($2, $3, 'member')
	`, ownerID, memberID, groupID)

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
	matchesService := matchessvc.NewService(matchesStore, policyService, groups.NewRules(), matchessvc.NewMemoryUpdateBroker(), "https://tabclash.party")
	ratingsStore := store.NewRatingsStore(pool)
	ratingsService := ratingssvc.NewService(ratingsStore)
	engagementStore := store.NewEngagementStore(pool)
	engagementService := engagementsvc.NewService(engagementStore)

	// Create a rated match: the creator gets an immutable 1000 seed and reminder
	// plus expiry jobs are queued transactionally.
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

	if _, err := matchesService.Join(ctx, memberID, match.Share.Token, matchessvc.SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	// Backdate the lobby so the global minimum duration has elapsed.
	execOK(t, pool, `
		UPDATE matches SET created_at = now() - interval '2 minutes' WHERE id = $1
	`, match.ID)
	execOK(t, pool, `
		UPDATE match_participants SET accepted_at = now() - interval '2 minutes' WHERE match_id = $1
	`, match.ID)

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
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_recompute'`); got != 1 {
		t.Errorf("rating jobs = %d, want 1", got)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind IN ('engagement_match_valid', 'engagement_confirmation')`); got != 2 {
		t.Errorf("engagement jobs = %d, want 2", got)
	}

	// Replay the group rating chain: 1000 vs 1000, winner gets +20 with K=40.
	if err := ratingsService.Recompute(ctx, groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute() error = %v", err)
	}
	var ownerRating, memberRating, ownerPlayed, memberPlayed int
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played FROM rating_snapshots
		WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'
	`, ownerID, groupID).Scan(&ownerRating, &ownerPlayed); err != nil {
		t.Fatalf("query owner snapshot: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played FROM rating_snapshots
		WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'
	`, memberID, groupID).Scan(&memberRating, &memberPlayed); err != nil {
		t.Fatalf("query member snapshot: %v", err)
	}
	if ownerRating != 1020 || memberRating != 980 || ownerPlayed != 1 || memberPlayed != 1 {
		t.Errorf("ratings = owner %d (%d played) member %d (%d played)", ownerRating, ownerPlayed, memberRating, memberPlayed)
	}
	if got := rowCount(`SELECT count(*) FROM rating_changes WHERE group_id = $1`, groupID); got != 2 {
		t.Errorf("rating change rows = %d, want 2", got)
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
	// Owner: valid 10 + win 5 + first_match 25 + first_win 25 = 65.
	// Member: valid 10 + first_match 25 + explicit confirmation 2 = 37.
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
	notifications, err := engagementService.ListNotifications(ctx, ownerID, 10)
	if err != nil || len(notifications) != 2 {
		t.Fatalf("ListNotifications() = %+v, %v", notifications, err)
	}
	if err := engagementService.MarkNotificationRead(ctx, ownerID, notifications[0].ID); err != nil {
		t.Fatalf("MarkNotificationRead() error = %v", err)
	}

	// A dispute is a review flag: state and ratings stay, engagement queries
	// exclude the match while the dispute is open.
	dispute, err := matchesService.Dispute(ctx, memberID, match.ID, matchessvc.DisputeInput{Reason: "wrong score"})
	if err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	if dispute.Match.State != matchessvc.StateValid || dispute.Dispute.Status != matchessvc.DisputeStatusOpen {
		t.Errorf("dispute response = %+v", dispute)
	}
	if loaded, err := matchesService.Get(ctx, ownerID, match.ID); err != nil || loaded.State != matchessvc.StateValid || !loaded.HasOpenDispute {
		t.Errorf("match after dispute = %+v, %v", loaded, err)
	}
	disputedStreak, err := engagementService.Streak(ctx, ownerID)
	if err != nil || disputedStreak.CurrentWeekHasMatch || disputedStreak.CurrentStreak != 0 {
		t.Errorf("streak with open dispute = %+v, %v", disputedStreak, err)
	}
	disputedRivalries, err := engagementService.Rivalries(ctx, ownerID, groupID, "foosball", "singles")
	if err != nil || len(disputedRivalries.Rivals) != 0 {
		t.Errorf("rivalries with open dispute = %+v, %v", disputedRivalries, err)
	}
	disputedRecap, err := engagementService.Recap(ctx, ownerID, "")
	if err != nil || disputedRecap.HasMatches {
		t.Errorf("recap with open dispute = %+v, %v", disputedRecap, err)
	}
	if err := ratingsService.Recompute(ctx, groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute(disputed valid) error = %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT rating FROM rating_snapshots WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'`, ownerID, groupID).Scan(&ownerRating); err != nil || ownerRating != 1020 {
		t.Errorf("rating with open dispute = %d, %v; want 1020", ownerRating, err)
	}

	// Admin resolution to void reverses ratings only, never XP or achievements.
	if _, err := matchesService.Resolve(ctx, ownerID, match.ID, matchessvc.ResolveInput{Resolution: "voided"}); err != nil {
		t.Fatalf("Resolve(voided) error = %v", err)
	}
	if loaded, err := matchesService.Get(ctx, ownerID, match.ID); err != nil || loaded.State != matchessvc.StateVoided || loaded.HasOpenDispute {
		t.Errorf("match after void = %+v, %v", loaded, err)
	}
	if err := ratingsService.Recompute(ctx, groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute(voided) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM rating_snapshots WHERE group_id = $1`, groupID); got != 0 {
		t.Errorf("snapshots after void = %d, want 0", got)
	}
	if got := rowCount(`SELECT count(*) FROM rating_changes WHERE group_id = $1`, groupID); got != 0 {
		t.Errorf("rating changes after void = %d, want 0", got)
	}
	if afterVoidXP, err := engagementService.XP(ctx, ownerID); err != nil || afterVoidXP.Total != 65 {
		t.Errorf("owner xp after void = %+v, %v; want unchanged 65", afterVoidXP, err)
	}
	if got := rowCount(`SELECT count(*) FROM user_achievements WHERE user_id = $1`, ownerID); got != 2 {
		t.Errorf("achievements after void = %d, want permanent 2", got)
	}

	// Reinstatement restores the match and ratings.
	if _, err := matchesService.Resolve(ctx, ownerID, match.ID, matchessvc.ResolveInput{Resolution: "reinstated"}); err != nil {
		t.Fatalf("Resolve(reinstated) error = %v", err)
	}
	if err := ratingsService.Recompute(ctx, groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute(reinstated) error = %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT rating FROM rating_snapshots WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'`, ownerID, groupID).Scan(&ownerRating); err != nil || ownerRating != 1020 {
		t.Errorf("rating after reinstatement = %d, %v; want 1020", ownerRating, err)
	}

	// Editing the score recomputes ratings from the new winner.
	if _, err := matchesService.Edit(ctx, ownerID, match.ID, matchessvc.EditInput{
		Score: &matchessvc.ResultInput{Final: []int{7, 10}},
	}); err != nil {
		t.Fatalf("Edit(score) error = %v", err)
	}
	if err := ratingsService.Recompute(ctx, groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute(edited) error = %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT rating FROM rating_snapshots WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'`, ownerID, groupID).Scan(&ownerRating); err != nil || ownerRating != 980 {
		t.Errorf("owner rating after flip = %d, %v; want 980", ownerRating, err)
	}
	if err := pool.QueryRow(ctx, `SELECT rating FROM rating_snapshots WHERE user_id = $1 AND group_id = $2 AND sport = 'foosball' AND format = 'singles'`, memberID, groupID).Scan(&memberRating); err != nil || memberRating != 1020 {
		t.Errorf("member rating after flip = %d, %v; want 1020", memberRating, err)
	}
	// The edit enqueued an engagement job for the new winner: XP for the
	// previous winner is not reversed, and the new winner earns win XP and
	// First win based on the edited history.
	if err := engagementService.ProcessMatchValid(ctx, match.ID); err != nil {
		t.Fatalf("ProcessMatchValid(edited) error = %v", err)
	}
	if xp, err := engagementService.XP(ctx, memberID); err != nil || xp.Total != 67 {
		t.Errorf("member xp after edited win = %+v, %v; want 67", xp, err)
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
	if _, err := matchesService.Join(ctx, memberID, friendly.Share.Token, matchessvc.SideB); err != nil {
		t.Fatalf("Join(friendly) error = %v", err)
	}
	execOK(t, pool, `UPDATE matches SET created_at = now() - interval '3 minutes' WHERE id = $1`, friendly.ID)
	execOK(t, pool, `UPDATE match_participants SET accepted_at = now() - interval '3 minutes' WHERE match_id = $1`, friendly.ID)
	if _, err := matchesService.SubmitResult(ctx, ownerID, friendly.ID, matchessvc.ResultInput{Final: []int{11, 9}}); err != nil {
		t.Fatalf("SubmitResult(friendly) error = %v", err)
	}
	ratingJobsBefore := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_recompute'`)
	if _, err := matchesService.Confirm(ctx, memberID, friendly.ID); err != nil {
		t.Fatalf("Confirm(friendly) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_recompute'`); got != ratingJobsBefore {
		t.Errorf("friendly enqueued rating recompute: before %d after %d", ratingJobsBefore, got)
	}
	if err := engagementService.ProcessMatchValid(ctx, friendly.ID); err != nil {
		t.Fatalf("ProcessMatchValid(friendly) error = %v", err)
	}
	if err := engagementService.ProcessConfirmation(ctx, friendly.ID, memberID); err != nil {
		t.Fatalf("ProcessConfirmation(friendly) error = %v", err)
	}
	// Owner gains friendly valid 10 + win 5 = +15 (total 80); member gains valid
	// 10 + explicit confirmation 2 = +12 (67 + 12 = 79).
	if xp, err := engagementService.XP(ctx, ownerID); err != nil || xp.Total != 80 {
		t.Errorf("owner xp after friendly = %+v, %v; want 80", xp, err)
	}
	if xp, err := engagementService.XP(ctx, memberID); err != nil || xp.Total != 79 {
		t.Errorf("member xp after friendly = %+v, %v; want 79", xp, err)
	}
	if err := ratingsService.Recompute(ctx, groupID, "table_tennis", "singles"); err != nil {
		t.Fatalf("Recompute(friendly) error = %v", err)
	}
	if got := rowCount(`SELECT count(*) FROM rating_snapshots WHERE group_id = $1 AND sport = 'table_tennis'`, groupID); got != 0 {
		t.Errorf("friendly produced %d rating snapshots, want 0", got)
	}
	ttRivalries, err := engagementService.Rivalries(ctx, ownerID, groupID, "table_tennis", "singles")
	if err != nil || len(ttRivalries.Rivals) != 1 || ttRivalries.Rivals[0].UserID != memberID {
		t.Errorf("friendly rivalries = %+v, %v", ttRivalries, err)
	}
}

func TestMVP1GroupSeedingUsesExistingGroupRatings(t *testing.T) {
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

	// Match-weighted reference across two existing group ratings for the same
	// sport/format: (1200*1 + 1100*3) / 4 = 1125;
	// seed = round(1000 + 0.75 * (1125 - 1000)) = round(1093.75) = 1094.
	execOK(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating, matches_played) VALUES
			($1, $2, $3, 'foosball', 'singles', 1200, 1),
			($4, $2, $5, 'foosball', 'singles', 1100, 3)
	`, uuid.New(), userID, oldGroup, uuid.New(), otherGroup)

	matchesService := matchessvc.NewService(
		store.NewMatchesStore(pool), policy.NewPolicyService(), groups.NewRules(),
		matchessvc.NewMemoryUpdateBroker(), "https://tabclash.party",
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

func TestMVP1LifecycleAndJobsStore(t *testing.T) {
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
	rawSettings, err := json.Marshal(groups.DefaultSettings())
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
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
	// Start from an empty queue so due-time assertions are deterministic.
	execOK(t, pool, `DELETE FROM jobs`)
	now := time.Now().UTC().Truncate(time.Second)

	// Open match with reminder and expiry jobs scheduled.
	openID := uuid.New()
	openMatch := matchessvc.Match{
		ID: openID, GroupID: groupID, CreatedBy: ownerID,
		Sport: matchessvc.SportFoosball, Format: matchessvc.FormatSingles,
		State: matchessvc.StateOpen, BestOf: 1, CreatedAt: now,
		ReminderAt: now.Add(time.Hour), ExpiryAt: now.Add(2 * time.Hour),
		ShareToken: "lifecycle-open-token",
	}
	createdEvent := matchessvc.Event{ID: uuid.New(), Type: "created", ActorID: &ownerID, Data: json.RawMessage(`{}`), CreatedAt: now}
	if err := matchesStore.CreateMatch(ctx, openMatch, matchessvc.Participant{UserID: ownerID, Side: matchessvc.SideA, AcceptedAt: &now}, createdEvent); err != nil {
		t.Fatalf("CreateMatch(open) error = %v", err)
	}
	if err := matchesStore.JoinMatch(ctx, matchessvc.JoinInput{
		MatchID: openID, UserID: memberID, Side: matchessvc.SideB, AcceptedAt: now, EventID: uuid.New(),
	}); err != nil {
		t.Fatalf("JoinMatch(open) error = %v", err)
	}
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
	if err := jobsStore.CompleteJob(ctx, reminderJob.ID, now.Add(time.Hour)); err != nil {
		t.Fatalf("CompleteJob(reminder) error = %v", err)
	}
	if err := matchesStore.ExpireMatch(ctx, openID, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("ExpireMatch() error = %v", err)
	}
	if err := matchesStore.ExpireMatch(ctx, openID, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("ExpireMatch(replay) error = %v", err)
	}
	if loaded, err := matchesStore.GetMatch(ctx, openID); err != nil || loaded.State != matchessvc.StateExpired {
		t.Errorf("expired match = %+v, %v", loaded, err)
	}
	if got := rowCount(`SELECT count(*) FROM match_events WHERE match_id = $1 AND type = 'expired'`, openID); got != 1 {
		t.Errorf("expired events = %d, want 1", got)
	}
	expiryJob, ok, err := jobsStore.ClaimJob(ctx, "worker", now.Add(2*time.Hour))
	if err != nil || !ok || expiryJob.Kind != "match_expiry" {
		t.Fatalf("ClaimJob(expiry) = %+v, %v, %v", expiryJob, ok, err)
	}
	if err := jobsStore.CompleteJob(ctx, expiryJob.ID, now.Add(2*time.Hour)); err != nil {
		t.Fatalf("CompleteJob(expiry) error = %v", err)
	}

	// Auto-validation moves pending to valid without confirmed_by and queues a
	// rating recompute plus engagement job.
	autoID := uuid.New()
	autoMatch := matchessvc.Match{
		ID: autoID, GroupID: groupID, CreatedBy: ownerID,
		Sport: matchessvc.SportFoosball, Format: matchessvc.FormatSingles,
		State: matchessvc.StateOpen, BestOf: 1, CreatedAt: now, ShareToken: "lifecycle-auto-token",
	}
	autoCreatedEvent := createdEvent
	autoCreatedEvent.ID = uuid.New()
	if err := matchesStore.CreateMatch(ctx, autoMatch, matchessvc.Participant{UserID: ownerID, Side: matchessvc.SideA, AcceptedAt: &now}, autoCreatedEvent); err != nil {
		t.Fatalf("CreateMatch(auto) error = %v", err)
	}
	if err := matchesStore.JoinMatch(ctx, matchessvc.JoinInput{
		MatchID: autoID, UserID: memberID, Side: matchessvc.SideB, AcceptedAt: now, EventID: uuid.New(),
	}); err != nil {
		t.Fatalf("JoinMatch(auto) error = %v", err)
	}
	submittedAt := now.Add(2 * time.Minute)
	if err := matchesStore.MarkResultPending(ctx, matchessvc.ResultTransition{
		MatchID: autoID, UserID: ownerID, Score: matchessvc.Score{Final: []int{10, 7}},
		SubmittedAt: submittedAt, EventID: uuid.New(), AutoValidateAt: now.Add(24 * time.Hour),
	}); err != nil {
		t.Fatalf("MarkResultPending() error = %v", err)
	}
	resultJob, ok, err := jobsStore.ClaimJob(ctx, "worker", now.Add(24*time.Hour))
	if err != nil || !ok || resultJob.Kind != "result_auto_validate" {
		t.Fatalf("ClaimJob(auto validate) = %+v, %v, %v", resultJob, ok, err)
	}
	if err := jobsStore.CompleteJob(ctx, resultJob.ID, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("CompleteJob(auto validate) error = %v", err)
	}
	autoAt := now.Add(24 * time.Hour)
	if err := matchesStore.AutoValidateMatch(ctx, autoID, autoAt); err != nil {
		t.Fatalf("AutoValidateMatch() error = %v", err)
	}
	if err := matchesStore.AutoValidateMatch(ctx, autoID, autoAt); err != nil {
		t.Fatalf("AutoValidateMatch(replay) error = %v", err)
	}
	loaded, err := matchesStore.GetMatch(ctx, autoID)
	if err != nil || loaded.State != matchessvc.StateValid || loaded.ConfirmedBy != nil || loaded.ValidAt == nil {
		t.Errorf("auto-validated match = %+v, %v", loaded, err)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'rating_recompute' AND payload->>'match_id' = $1`, autoID.String()); got != 1 {
		t.Errorf("auto rating jobs = %d, want 1", got)
	}
	if got := rowCount(`SELECT count(*) FROM jobs WHERE kind = 'engagement_match_valid' AND payload->>'match_id' = $1`, autoID.String()); got != 1 {
		t.Errorf("auto engagement jobs = %d, want 1", got)
	}
	if got := rowCount(`SELECT count(*) FROM match_events WHERE match_id = $1 AND type = 'auto_validated'`, autoID); got != 1 {
		t.Errorf("auto_validated events = %d, want 1", got)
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
		if err := jobsStore.CompleteJob(ctx, job.ID, autoAt); err != nil {
			t.Fatalf("CompleteJob(auto) error = %v", err)
		}
	}
	if !claimedKinds["rating_recompute"] || !claimedKinds["engagement_match_valid"] {
		t.Errorf("claimed auto jobs = %v, want rating_recompute and engagement_match_valid", claimedKinds)
	}

	// Stale running jobs are requeued and retried with incremented attempts.
	staleID := uuid.New()
	execOK(t, pool, `
		INSERT INTO jobs (id, kind, payload, dedupe_key, run_at)
		VALUES ($1, 'match_expiry', '{"match_id":"lifecycle-stale"}'::jsonb, 'lifecycle-stale', $2)
	`, staleID, autoAt.Add(-time.Minute))
	staleJob, ok, err := jobsStore.ClaimJob(ctx, "worker", autoAt)
	if err != nil || !ok || staleJob.ID != staleID {
		t.Fatalf("ClaimJob(stale) = %+v, %v, %v", staleJob, ok, err)
	}
	if err := jobsStore.RequeueStale(ctx, autoAt.Add(10*time.Minute), 5*time.Minute, 10); err != nil {
		t.Fatalf("RequeueStale() error = %v", err)
	}
	reclaimed, ok, err := jobsStore.ClaimJob(ctx, "worker2", autoAt.Add(10*time.Minute))
	if err != nil || !ok || reclaimed.ID != staleJob.ID || reclaimed.Attempts != staleJob.Attempts+1 {
		t.Errorf("reclaimed job = %+v, %v, %v; want id %v attempts %d", reclaimed, ok, err, staleJob.ID, staleJob.Attempts+1)
	}
}

func TestMVP1LeaderboardQueryAndMembership(t *testing.T) {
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
	rawSettings, err := json.Marshal(groups.DefaultSettings())
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	execOK(t, pool, `INSERT INTO groups (id, created_by, name, settings) VALUES ($1, $2, 'Demo Group', $3::jsonb)`, groupID, alice, string(rawSettings))
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $3, 'owner'), ($2, $3, 'member')`, alice, bob, groupID)

	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	insertMatch := func(index int, final [2]int, friendly bool) uuid.UUID {
		id := uuid.New()
		at := base.Add(time.Duration(index) * time.Hour)
		score, _ := json.Marshal(matchessvc.Score{Final: []int{final[0], final[1]}})
		execOK(t, pool, `
			INSERT INTO matches (
				id, group_id, created_by, submitted_by, sport, format, state, best_of,
				score, submitted_at, valid_at, friendly, share_token, created_at
			) VALUES ($1, $2, $3, $3, 'foosball', 'singles', 'valid', 1, $4::jsonb, $5, $5, $6, $7, $5)
		`, id, groupID, alice, string(score), at, friendly, "leaderboard-share-"+id.String())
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
		id := insertMatch(i, [2]int{10, 5}, false)
		if i == 0 {
			ratedID = id
		}
	}
	friendlyID := insertMatch(5, [2]int{5, 10}, true)

	ratingsService := ratingssvc.NewService(store.NewRatingsStore(pool))
	if err := ratingsService.Recompute(ctx, groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute() error = %v", err)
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

	// An open dispute on a valid rated match does not remove it from ratings.
	execOK(t, pool, `
		INSERT INTO match_disputes (id, match_id, opened_by, reason)
		VALUES ($1, $2, $3, 'review flag')
	`, uuid.New(), ratedID, bob)
	if err := ratingsService.Recompute(ctx, groupID, "foosball", "singles"); err != nil {
		t.Fatalf("Recompute() error = %v", err)
	}
	if got := board.Entries[0].MatchesPlayed; got != 5 {
		t.Errorf("alice matches = %d, want 5", got)
	}
	var friendlySnapshotCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM rating_changes WHERE match_id = $1
	`, friendlyID).Scan(&friendlySnapshotCount); err != nil {
		t.Fatalf("query friendly rating changes: %v", err)
	}
	if friendlySnapshotCount != 0 {
		t.Errorf("friendly rating changes = %d, want 0", friendlySnapshotCount)
	}
}
