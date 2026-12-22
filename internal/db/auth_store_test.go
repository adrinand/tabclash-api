package db

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	authsvc "github.com/adrinand/tabclash-api/internal/service/auth"
	placementsvc "github.com/adrinand/tabclash-api/internal/service/placement"
	policysvc "github.com/adrinand/tabclash-api/internal/service/policy"
	"github.com/adrinand/tabclash-api/internal/store"
)

func TestAuthStoreSessionLifecycle(t *testing.T) {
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

	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Ana')`, userID)

	svc := authsvc.NewService(
		store.NewAccountsStore(pool),
		placementsvc.NewService(store.NewRatingsStore(pool)),
		policysvc.NewPolicyService(),
		720*time.Hour,
		time.Hour,
	)
	rawToken, expiresAt, err := svc.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(rawToken)
	if err != nil || len(decoded) != authsvc.SessionTokenBytes {
		t.Fatalf("raw token decode len = %d, err = %v", len(decoded), err)
	}
	if expiresAt.Before(time.Now().Add(719 * time.Hour)) {
		t.Errorf("expiresAt = %v, want about 30 days from now", expiresAt)
	}

	var (
		storedID      []byte
		storedUserID  uuid.UUID
		lastSeenAt    time.Time
		storedExpires time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT id, user_id, last_seen_at, expires_at FROM sessions WHERE user_id = $1
	`, userID).Scan(&storedID, &storedUserID, &lastSeenAt, &storedExpires); err != nil {
		t.Fatalf("query session: %v", err)
	}
	if !bytes.Equal(storedID, authsvc.HashToken(rawToken)) {
		t.Error("stored session id is not SHA-256 hash of raw token")
	}
	if len(storedID) != 32 {
		t.Errorf("stored session id length = %d, want 32", len(storedID))
	}
	if storedUserID != userID {
		t.Errorf("stored session user = %v, want %v", storedUserID, userID)
	}

	state, err := svc.Authenticate(ctx, rawToken)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if state.User.ID != userID || state.User.Name != "Ana" {
		t.Errorf("authenticated user = %+v", state.User)
	}
	if state.Refreshed {
		t.Error("fresh session was refreshed on first use")
	}

	// Slide expiry when last_seen_at is older than the refresh interval.
	execOK(t, pool, `
		UPDATE sessions SET last_seen_at = now() - interval '2 hours', expires_at = now() + interval '1 hour'
		WHERE id = $1
	`, storedID)
	state, err = svc.Authenticate(ctx, rawToken)
	if err != nil {
		t.Fatalf("Authenticate() after staleness error = %v", err)
	}
	if !state.Refreshed {
		t.Error("stale session was not refreshed")
	}
	var refreshedLastSeen, refreshedExpires time.Time
	if err := pool.QueryRow(ctx, `SELECT last_seen_at, expires_at FROM sessions WHERE id = $1`, storedID).Scan(&refreshedLastSeen, &refreshedExpires); err != nil {
		t.Fatalf("query refreshed session: %v", err)
	}
	if time.Since(refreshedLastSeen) > time.Minute {
		t.Errorf("last_seen_at = %v, want near now", refreshedLastSeen)
	}
	if refreshedExpires.Before(time.Now().Add(719 * time.Hour)) {
		t.Errorf("expires_at = %v, want extended about 30 days", refreshedExpires)
	}

	// Expired sessions are rejected. Keep created_at before expires_at to
	// satisfy the schema's expiry check.
	execOK(t, pool, `
		UPDATE sessions
		SET created_at = now() - interval '1 day', expires_at = now() - interval '1 minute'
		WHERE id = $1
	`, storedID)
	if _, err := svc.Authenticate(ctx, rawToken); !errors.Is(err, service.ErrUnauthenticated) {
		t.Fatalf("Authenticate(expired) error = %v, want ErrUnauthenticated", err)
	}

	// Logout deletes only the current session.
	rawToken2, _, err := svc.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession() #2 error = %v", err)
	}
	if err := svc.Logout(ctx, authsvc.HashToken(rawToken2)); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	if _, err := svc.Authenticate(ctx, rawToken2); !errors.Is(err, service.ErrUnauthenticated) {
		t.Fatalf("Authenticate(logged out) error = %v, want ErrUnauthenticated", err)
	}

	// Logout-all deletes every session for the user.
	rawToken3, _, err := svc.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession() #3 error = %v", err)
	}
	rawToken4, _, err := svc.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession() #4 error = %v", err)
	}
	if err := svc.LogoutAll(ctx, userID); err != nil {
		t.Fatalf("LogoutAll() error = %v", err)
	}
	for _, token := range []string{rawToken3, rawToken4} {
		if _, err := svc.Authenticate(ctx, token); !errors.Is(err, service.ErrUnauthenticated) {
			t.Errorf("Authenticate(%q) error = %v, want ErrUnauthenticated", token, err)
		}
	}
	var remaining int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE user_id = $1`, userID).Scan(&remaining); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if remaining != 0 {
		t.Errorf("remaining sessions = %d, want 0", remaining)
	}
}

func TestAuthStoreMeAndLeaderboardOptIn(t *testing.T) {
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

	user1 := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	user2 := uuid.MustParse("01900000-0000-7000-8000-000000000002")
	user3 := uuid.MustParse("01900000-0000-7000-8000-000000000003")
	user4 := uuid.MustParse("01900000-0000-7000-8000-000000000004")
	execOK(t, pool, `
		INSERT INTO users (id, name, email, avatar) VALUES
			($1, 'Ana', 'ana@example.com', NULL),
			($2, 'Ben', NULL, NULL),
			($3, 'Cara', NULL, NULL),
			($4, 'Dani', NULL, NULL)
	`, user1, user2, user3, user4)
	execOK(t, pool, `
		INSERT INTO identities (id, user_id, provider, subject) VALUES
			($1, $2, 'slack', 'slack-sub'),
			($3, $2, 'google', 'google-sub')
	`, uuid.NewString(), user1, uuid.NewString())

	insertMatch := func(sport, format, state string, generalExcluded bool, participants map[uuid.UUID]string) uuid.UUID {
		id := uuid.New()
		execOK(t, pool, `
			INSERT INTO matches (id, created_by, sport, format, state, best_of, general_excluded, share_token)
			VALUES ($1, $2, $3, $4, $5, 1, $6, $7)
		`, id, user1, sport, format, state, generalExcluded, id.String())
		for userID, side := range participants {
			execOK(t, pool, `
				INSERT INTO match_participants (match_id, user_id, side, group_member_at_play)
				VALUES ($1, $2, $3, true)
			`, id, userID, side)
		}
		return id
	}

	// Foosball singles: valid, one opponent.
	insertMatch("foosball", "singles", "valid", false, map[uuid.UUID]string{
		user1: "A",
		user2: "B",
	})
	// Foosball doubles: teammate is not an opponent; two distinct opponents.
	insertMatch("foosball", "doubles", "valid", false, map[uuid.UUID]string{
		user1: "A",
		user2: "A",
		user3: "B",
		user4: "B",
	})
	// Excluded and non-valid matches do not count toward placement.
	insertMatch("table_tennis", "singles", "valid", true, map[uuid.UUID]string{
		user1: "A",
		user2: "B",
	})
	insertMatch("table_tennis", "singles", "pending", false, map[uuid.UUID]string{
		user1: "A",
		user2: "B",
	})

	execOK(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, scope_type, sport, format, rating, matches_played)
		VALUES ($1, $2, 'general', 'foosball', 'singles', 1000, 0)
	`, uuid.NewString(), user1)
	var beforeRatingValue, beforeMatchesPlayed int
	var beforeUpdatedAt time.Time
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played, updated_at FROM rating_snapshots
		WHERE user_id = $1 AND scope_type = 'general' AND sport = 'foosball' AND format = 'singles'
	`, user1).Scan(&beforeRatingValue, &beforeMatchesPlayed, &beforeUpdatedAt); err != nil {
		t.Fatalf("query rating snapshot before: %v", err)
	}

	svc := authsvc.NewService(
		store.NewAccountsStore(pool),
		placementsvc.NewService(store.NewRatingsStore(pool)),
		policysvc.NewPolicyService(),
		720*time.Hour,
		time.Hour,
	)
	me, err := svc.Me(ctx, user1)
	if err != nil {
		t.Fatalf("Me() error = %v", err)
	}
	if me.ID != user1 || me.Name != "Ana" || me.Email == nil || *me.Email != "ana@example.com" || me.Avatar != nil {
		t.Errorf("Me profile = %+v", me)
	}
	if len(me.Identities) != 2 || me.Identities[0].Provider != "google" || me.Identities[1].Provider != "slack" {
		t.Errorf("Identities = %+v", me.Identities)
	}
	if me.LeaderboardOptIn || me.GeneralBoardStatus != "eligible" || me.IsPlatformAdmin {
		t.Errorf("Me flags = %+v", me)
	}
	if len(me.Placement) != 4 {
		t.Fatalf("Placement entries = %d, want 4: %+v", len(me.Placement), me.Placement)
	}
	progress := make(map[string]placementsvc.PlacementProgress)
	for _, entry := range me.Placement {
		progress[entry.Sport+"/"+entry.Format] = entry
		if entry.MatchesRequired != placementsvc.MatchesRequired || entry.OpponentsRequired != placementsvc.OpponentsRequired {
			t.Errorf("placement requirements = %+v", entry)
		}
	}
	if got := progress["foosball/singles"]; got.Matches != 1 || got.Opponents != 1 || got.Placed {
		t.Errorf("foosball/singles progress = %+v, want 1 match, 1 opponent", got)
	}
	if got := progress["foosball/doubles"]; got.Matches != 1 || got.Opponents != 2 || got.Placed {
		t.Errorf("foosball/doubles progress = %+v, want 1 match, 2 opponents", got)
	}
	if got := progress["table_tennis/singles"]; got.Matches != 0 || got.Opponents != 0 {
		t.Errorf("table_tennis/singles progress = %+v, want 0/0", got)
	}
	if got := progress["table_tennis/doubles"]; got.Matches != 0 || got.Opponents != 0 {
		t.Errorf("table_tennis/doubles progress = %+v, want 0/0", got)
	}

	updated, err := svc.UpdateLeaderboardOptIn(ctx, user1, true)
	if err != nil {
		t.Fatalf("UpdateLeaderboardOptIn(true) error = %v", err)
	}
	if !updated.LeaderboardOptIn {
		t.Error("returned Me did not enable leaderboard_opt_in")
	}
	var persisted bool
	if err := pool.QueryRow(ctx, `SELECT leaderboard_opt_in FROM users WHERE id = $1`, user1).Scan(&persisted); err != nil {
		t.Fatalf("query opt-in: %v", err)
	}
	if !persisted {
		t.Error("leaderboard_opt_in was not persisted")
	}
	var afterRatingValue, afterMatchesPlayed int
	var afterUpdatedAt time.Time
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played, updated_at FROM rating_snapshots
		WHERE user_id = $1 AND scope_type = 'general' AND sport = 'foosball' AND format = 'singles'
	`, user1).Scan(&afterRatingValue, &afterMatchesPlayed, &afterUpdatedAt); err != nil {
		t.Fatalf("query rating snapshot after: %v", err)
	}
	if afterRatingValue != beforeRatingValue || afterMatchesPlayed != beforeMatchesPlayed || !afterUpdatedAt.Equal(beforeUpdatedAt) {
		t.Errorf("opt-in changed rating snapshot: before rating=%d matches=%d updated=%v, after rating=%d matches=%d updated=%v",
			beforeRatingValue, beforeMatchesPlayed, beforeUpdatedAt, afterRatingValue, afterMatchesPlayed, afterUpdatedAt)
	}

	updated, err = svc.UpdateLeaderboardOptIn(ctx, user1, false)
	if err != nil {
		t.Fatalf("UpdateLeaderboardOptIn(false) error = %v", err)
	}
	if updated.LeaderboardOptIn {
		t.Error("returned Me did not disable leaderboard_opt_in")
	}

	// Deleted users cannot load account data or authenticate an existing session.
	rawToken, _, err := svc.CreateSession(ctx, user1)
	if err != nil {
		t.Fatalf("CreateSession() before delete error = %v", err)
	}
	if _, err := svc.Authenticate(ctx, rawToken); err != nil {
		t.Fatalf("Authenticate() before delete error = %v", err)
	}
	execOK(t, pool, `UPDATE users SET deleted_at = now() WHERE id = $1`, user1)
	if _, err := svc.Me(ctx, user1); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("Me(deleted user) error = %v, want ErrUnauthenticated", err)
	}
	if _, err := svc.Authenticate(ctx, rawToken); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("Authenticate(deleted user session) error = %v, want ErrUnauthenticated", err)
	}
}

func TestAuthStoreDeleteAccountAnonymizesAndPreservesHistory(t *testing.T) {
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

	accounts := store.NewAccountsStore(pool)
	svc := authsvc.NewService(
		accounts,
		placementsvc.NewService(store.NewRatingsStore(pool)),
		policysvc.NewPolicyService(),
		720*time.Hour,
		time.Hour,
	)

	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	opponentID := uuid.MustParse("01900000-0000-7000-8000-000000000002")
	groupID := uuid.New()
	matchID := uuid.New()

	execOK(t, pool, `
		INSERT INTO users (id, name, email, avatar, leaderboard_opt_in) VALUES
			($1, 'Ana', 'ana@example.com', 'https://example.com/ana.png', true),
			($2, 'Ben', 'ben@example.com', NULL, true)
	`, userID, opponentID)
	execOK(t, pool, `
		INSERT INTO identities (id, user_id, provider, subject) VALUES
			($1, $2, 'google', 'google-sub'),
			($3, $2, 'slack', 'slack-sub'),
			($4, $5, 'google', 'google-other')
	`, uuid.New(), userID, uuid.New(), uuid.New(), opponentID)
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Demo Group')`, groupID, userID)
	execOK(t, pool, `
		INSERT INTO memberships (user_id, group_id, role) VALUES
			($1, $2, 'owner'),
			($3, $2, 'member')
	`, userID, groupID, opponentID)
	execOK(t, pool, `
		INSERT INTO matches (id, group_id, created_by, submitted_by, sport, format, state, best_of, share_token)
		VALUES ($1, $2, $3, $3, 'foosball', 'singles', 'valid', 1, 'auth-store-share-1')
	`, matchID, groupID, userID)
	execOK(t, pool, `
		INSERT INTO match_participants (match_id, user_id, side, group_member_at_play) VALUES
			($1, $2, 'A', true),
			($1, $3, 'B', true)
	`, matchID, userID, opponentID)
	execOK(t, pool, `
		INSERT INTO match_events (id, match_id, actor_id, type)
		VALUES ($1, $2, $3, 'created')
	`, uuid.New(), matchID, userID)
	execOK(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, scope_type, sport, format, rating, matches_played) VALUES
			($1, $2, 'general', 'foosball', 'singles', 1050, 3),
			($3, $4, 'general', 'foosball', 'singles', 995, 4)
	`, uuid.New(), userID, uuid.New(), opponentID)
	execOK(t, pool, `
		INSERT INTO rating_changes (id, match_id, user_id, scope_type, sport, format, before, after, weight, weight_reason) VALUES
			($1, $2, $3, 'general', 'foosball', 'singles', 1050, 1040, 1.0, 'match result'),
			($4, $2, $5, 'general', 'foosball', 'singles', 995, 1005, 1.0, 'match result')
	`, uuid.New(), matchID, userID, uuid.New(), opponentID)
	execOK(t, pool, `
		INSERT INTO sessions (id, user_id, expires_at)
		VALUES ($1, $2, now() + interval '1 hour')
	`, bytes.Repeat([]byte{1}, 32), userID)

	targetRawSession, _, err := svc.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession(target) error = %v", err)
	}
	otherRawSession, _, err := svc.CreateSession(ctx, opponentID)
	if err != nil {
		t.Fatalf("CreateSession(other) error = %v", err)
	}

	targetMergeHash := bytes.Repeat([]byte{4}, 32)
	otherMergeHash := bytes.Repeat([]byte{5}, 32)
	execOK(t, pool, `
		INSERT INTO merge_tokens (id, token_hash, provider, subject, target_user_id, expires_at) VALUES
			($1, $2, 'google', 'target-new', $3, now() + interval '10 minutes'),
			($4, $5, 'google', 'other-new', $6, now() + interval '10 minutes')
	`, uuid.New(), targetMergeHash, userID, uuid.New(), otherMergeHash, opponentID)

	var beforeMatchCreatedAt, beforeTargetUpdatedAt, beforeOpponentUpdatedAt, beforeChangeCreatedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT created_at FROM matches WHERE id = $1`, matchID).Scan(&beforeMatchCreatedAt); err != nil {
		t.Fatalf("query match created_at: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT updated_at FROM rating_snapshots
		WHERE user_id = $1 AND scope_type = 'general' AND sport = 'foosball' AND format = 'singles'
	`, userID).Scan(&beforeTargetUpdatedAt); err != nil {
		t.Fatalf("query target rating updated_at: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT updated_at FROM rating_snapshots
		WHERE user_id = $1 AND scope_type = 'general' AND sport = 'foosball' AND format = 'singles'
	`, opponentID).Scan(&beforeOpponentUpdatedAt); err != nil {
		t.Fatalf("query opponent rating updated_at: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT created_at FROM rating_changes WHERE match_id = $1 AND user_id = $2
	`, matchID, userID).Scan(&beforeChangeCreatedAt); err != nil {
		t.Fatalf("query rating change created_at: %v", err)
	}

	if err := svc.DeleteAccount(ctx, userID, time.Now().UTC()); err != nil {
		t.Fatalf("DeleteAccount() error = %v", err)
	}

	var (
		deletedAt    time.Time
		name         string
		emailNull    bool
		avatarNull   bool
		stillPresent bool
	)
	if err := pool.QueryRow(ctx, `
		SELECT deleted_at, name, email IS NULL, avatar IS NULL
		FROM users WHERE id = $1
	`, userID).Scan(&deletedAt, &name, &emailNull, &avatarNull); err != nil {
		t.Fatalf("query anonymized user: %v", err)
	}
	if deletedAt.IsZero() || name != "Deleted user" || !emailNull || !avatarNull {
		t.Errorf("anonymized user = deleted_at %v name %q email_null %v avatar_null %v", deletedAt, name, emailNull, avatarNull)
	}

	countRows := func(query string, args ...any) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			t.Fatalf("count query failed: %v\nquery: %s", err, query)
		}
		return count
	}
	if got := countRows(`SELECT count(*) FROM users WHERE id = $1`, userID); got != 1 {
		t.Errorf("user rows = %d, want anonymized row preserved", got)
	}
	if got := countRows(`SELECT count(*) FROM identities WHERE user_id = $1`, userID); got != 0 {
		t.Errorf("target identities after delete = %d, want 0", got)
	}
	if got := countRows(`SELECT count(*) FROM identities WHERE user_id = $1`, opponentID); got != 1 {
		t.Errorf("other identities after delete = %d, want 1", got)
	}
	if got := countRows(`SELECT count(*) FROM sessions WHERE user_id = $1`, userID); got != 0 {
		t.Errorf("target sessions after delete = %d, want 0", got)
	}
	if got := countRows(`SELECT count(*) FROM sessions WHERE user_id = $1`, opponentID); got != 1 {
		t.Errorf("other sessions after delete = %d, want 1", got)
	}
	if got := countRows(`SELECT count(*) FROM merge_tokens WHERE target_user_id = $1`, userID); got != 0 {
		t.Errorf("target merge tokens after delete = %d, want 0", got)
	}
	if got := countRows(`SELECT count(*) FROM merge_tokens WHERE target_user_id = $1`, opponentID); got != 1 {
		t.Errorf("other merge tokens after delete = %d, want 1", got)
	}

	var (
		matchState     string
		matchCreatedAt time.Time
	)
	if err := pool.QueryRow(ctx, `SELECT state, created_at FROM matches WHERE id = $1`, matchID).Scan(&matchState, &matchCreatedAt); err != nil {
		t.Fatalf("query preserved match: %v", err)
	}
	if matchState != "valid" || !matchCreatedAt.Equal(beforeMatchCreatedAt) {
		t.Errorf("preserved match = state %q created_at %v, want valid and %v", matchState, matchCreatedAt, beforeMatchCreatedAt)
	}
	if got := countRows(`SELECT count(*) FROM match_participants WHERE match_id = $1`, matchID); got != 2 {
		t.Errorf("match participants after delete = %d, want 2", got)
	}
	if got := countRows(`SELECT count(*) FROM match_participants WHERE match_id = $1 AND user_id = $2`, matchID, userID); got != 1 {
		t.Errorf("deleted user participant row = %d, want preserved", got)
	}
	if got := countRows(`SELECT count(*) FROM match_events WHERE match_id = $1`, matchID); got != 1 {
		t.Errorf("match events after delete = %d, want 1", got)
	}

	var (
		targetRating    int
		targetMatches   int
		targetUpdated   time.Time
		opponentRating  int
		opponentMatches int
		opponentUpdated time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played, updated_at FROM rating_snapshots
		WHERE user_id = $1 AND scope_type = 'general' AND sport = 'foosball' AND format = 'singles'
	`, userID).Scan(&targetRating, &targetMatches, &targetUpdated); err != nil {
		t.Fatalf("query target rating after delete: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT rating, matches_played, updated_at FROM rating_snapshots
		WHERE user_id = $1 AND scope_type = 'general' AND sport = 'foosball' AND format = 'singles'
	`, opponentID).Scan(&opponentRating, &opponentMatches, &opponentUpdated); err != nil {
		t.Fatalf("query opponent rating after delete: %v", err)
	}
	if targetRating != 1050 || targetMatches != 3 || !targetUpdated.Equal(beforeTargetUpdatedAt) {
		t.Errorf("target rating changed: rating=%d matches=%d updated=%v want 1050/3/%v", targetRating, targetMatches, targetUpdated, beforeTargetUpdatedAt)
	}
	if opponentRating != 995 || opponentMatches != 4 || !opponentUpdated.Equal(beforeOpponentUpdatedAt) {
		t.Errorf("opponent rating changed: rating=%d matches=%d updated=%v want 995/4/%v", opponentRating, opponentMatches, opponentUpdated, beforeOpponentUpdatedAt)
	}

	var (
		changeAfter     int
		changeCreatedAt time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT after, created_at FROM rating_changes
		WHERE match_id = $1 AND user_id = $2
	`, matchID, userID).Scan(&changeAfter, &changeCreatedAt); err != nil {
		t.Fatalf("query preserved rating change: %v", err)
	}
	if changeAfter != 1040 || !changeCreatedAt.Equal(beforeChangeCreatedAt) {
		t.Errorf("rating change after delete = after %d created %v, want 1040 and %v", changeAfter, changeCreatedAt, beforeChangeCreatedAt)
	}
	if got := countRows(`SELECT count(*) FROM rating_changes WHERE match_id = $1`, matchID); got != 2 {
		t.Errorf("rating changes after delete = %d, want 2", got)
	}

	var (
		auditType       string
		auditDataValid  bool
		auditHasCreated bool
	)
	if err := pool.QueryRow(ctx, `
		SELECT type, data = '{"reason":"self_service"}'::jsonb, created_at IS NOT NULL
		FROM audit_events WHERE user_id = $1
	`, userID).Scan(&auditType, &auditDataValid, &auditHasCreated); err != nil {
		t.Fatalf("query audit event: %v", err)
	}
	if auditType != "account_deleted" || !auditDataValid || !auditHasCreated {
		t.Errorf("audit event = type %q data_valid %v has_created %v", auditType, auditDataValid, auditHasCreated)
	}
	if got := countRows(`SELECT count(*) FROM audit_events`); got != 1 {
		t.Errorf("audit events = %d, want 1", got)
	}

	if _, found, err := accounts.FindUserByIdentity(ctx, "google", "google-sub"); err != nil || found {
		t.Errorf("FindUserByIdentity(deleted identity) = found %v, err %v; want false", found, err)
	}
	if _, found, err := accounts.FindUserByEmail(ctx, "ana@example.com"); err != nil || found {
		t.Errorf("FindUserByEmail(deleted email) = found %v, err %v; want false", found, err)
	}
	if _, err := svc.Authenticate(ctx, targetRawSession); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("Authenticate(deleted session) error = %v, want ErrUnauthenticated", err)
	}
	if _, _, err := accounts.GetAccount(ctx, userID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("GetAccount(deleted user) error = %v, want ErrUnauthenticated", err)
	}
	if _, err := svc.Me(ctx, userID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("Me(deleted user) error = %v, want ErrUnauthenticated", err)
	}

	otherState, err := svc.Authenticate(ctx, otherRawSession)
	if err != nil {
		t.Fatalf("Authenticate(other session) error = %v", err)
	}
	if otherState.User.ID != opponentID {
		t.Errorf("other authenticated user = %v, want %v", otherState.User.ID, opponentID)
	}
	otherAccount, otherIdentities, err := accounts.GetAccount(ctx, opponentID)
	if err != nil {
		t.Fatalf("GetAccount(other) error = %v", err)
	}
	if otherAccount.Name != "Ben" || len(otherIdentities) != 1 || otherIdentities[0].Provider != "google" {
		t.Errorf("other account after delete = %+v identities %+v", otherAccount, otherIdentities)
	}

	// Repeating deletion is safe and records no duplicate audit event.
	if err := svc.DeleteAccount(ctx, userID, time.Now().UTC()); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("repeated DeleteAccount() error = %v, want ErrUnauthenticated", err)
	}
	if got := countRows(`SELECT count(*) FROM audit_events`); got != 1 {
		t.Errorf("audit events after repeat = %d, want 1", got)
	}
	if stillPresent = countRows(`SELECT count(*) FROM audit_events WHERE user_id = $1`, userID) == 1; !stillPresent {
		t.Error("audit event for deleted user missing after repeat")
	}
}
