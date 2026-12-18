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
		720*time.Hour,
		time.Hour,
	)
	rawToken, expiresAt, err := svc.CreateSession(ctx, userID)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(rawToken)
	if err != nil || len(decoded) != service.SessionTokenBytes {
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
			INSERT INTO matches (id, created_by, sport, format, state, best_of, general_excluded)
			VALUES ($1, $2, $3, $4, $5, 1, $6)
		`, id, user1, sport, format, state, generalExcluded)
		for userID, side := range participants {
			execOK(t, pool, `
				INSERT INTO match_participants (match_id, user_id, side, is_guest, group_member_at_play)
				VALUES ($1, $2, $3, false, true)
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
	progress := make(map[string]service.PlacementProgress)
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
