package db

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const migrationsDir = "../../migrations"

var schemaTables = []string{
	"users",
	"identities",
	"sessions",
	"merge_tokens",
	"groups",
	"memberships",
	"invites",
	"matches",
	"match_participants",
	"match_events",
	"match_disputes",
	"group_rating_seeds",
	"rating_snapshots",
	"rating_changes",
	"jobs",
	"achievements",
	"user_achievements",
	"xp_ledger",
	"slack_connections",
	"notifications",
	"audit_events",
}

func requireTestDatabaseURL(t *testing.T) string {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping Postgres integration test")
	}
	connConfig, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		// Do not wrap err: pgx parse errors can contain the connection string.
		t.Fatal("TEST_DATABASE_URL is not a valid Postgres connection string")
	}
	if !strings.HasSuffix(connConfig.Database, "_test") {
		t.Fatalf("refusing destructive migration tests: TEST_DATABASE_URL connects to database %q, which must end with _test", connConfig.Database)
	}
	if _, err := exec.LookPath("tern"); err != nil {
		t.Fatalf("tern CLI not found in PATH (install github.com/jackc/tern/v2@v2.4.3): %v", err)
	}
	return databaseURL
}

var (
	urlCredentialsPattern = regexp.MustCompile(`://[^/\s@]+@`)
	passwordPattern       = regexp.MustCompile(`(?i)password\s*=\s*\S+`)
)

func sanitizeTernOutput(out []byte, databaseURL string) string {
	text := string(out)
	if databaseURL != "" {
		text = strings.ReplaceAll(text, databaseURL, "[redacted]")
	}
	text = urlCredentialsPattern.ReplaceAllString(text, "://[redacted]@")
	text = passwordPattern.ReplaceAllString(text, "password=[redacted]")
	return text
}

func ternMigrate(ctx context.Context, databaseURL, destination string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "tern", "migrate",
		"--migrations", migrationsDir,
		"--conn-string", databaseURL,
		"--destination", destination,
	)
	return cmd.CombinedOutput()
}

func runTern(t *testing.T, databaseURL, destination string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := ternMigrate(ctx, databaseURL, destination)
	if err != nil {
		t.Fatalf("tern migrate --destination %s: %v\n%s", destination, err, sanitizeTernOutput(out, databaseURL))
	}
}

func tableExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, "public."+name).Scan(&exists); err != nil {
		t.Fatalf("check table %s: %v", name, err)
	}
	return exists
}

func execOK(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), query, args...); err != nil {
		t.Fatalf("exec failed: %v\nquery: %s", err, query)
	}
}

func execFails(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	_, err := pool.Exec(context.Background(), query, args...)
	if err == nil {
		t.Fatalf("exec succeeded, want constraint failure\nquery: %s", query)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || !strings.HasPrefix(pgErr.Code, "23") {
		t.Fatalf("exec failed for non-integrity reason (%v), want SQLSTATE class 23\nquery: %s", err, query)
	}
}

func TestSchemaMigrations(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	var currentDatabase string
	if err := pool.QueryRow(ctx, `SELECT current_database()`).Scan(&currentDatabase); err != nil {
		t.Fatalf("query current_database(): %v", err)
	}
	if !strings.HasSuffix(currentDatabase, "_test") {
		t.Fatalf("refusing destructive migration tests: connected to database %q, which must end with _test", currentDatabase)
	}

	// Start clean even if a previous run left the schema applied.
	runTern(t, databaseURL, "0")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	runTern(t, databaseURL, "last")

	for _, table := range schemaTables {
		if !tableExists(t, pool, table) {
			t.Fatalf("table %s missing after up", table)
		}
	}

	var playedAtColumns int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND column_name = 'played_at'
	`).Scan(&playedAtColumns); err != nil {
		t.Fatalf("query played_at columns: %v", err)
	}
	if playedAtColumns != 0 {
		t.Errorf("found %d played_at columns, want 0", playedAtColumns)
	}

	var isGuestColumns int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND column_name = 'is_guest'
	`).Scan(&isGuestColumns); err != nil {
		t.Fatalf("query is_guest columns: %v", err)
	}
	if isGuestColumns != 0 {
		t.Errorf("found %d is_guest columns, want 0", isGuestColumns)
	}

	var shareTokenColumns int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'matches' AND column_name = 'share_token'
	`).Scan(&shareTokenColumns); err != nil {
		t.Fatalf("query share_token columns: %v", err)
	}
	if shareTokenColumns != 0 {
		t.Errorf("found %d share_token columns, want 0", shareTokenColumns)
	}

	var shareTokenConstraints int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'public.matches'::regclass
		  AND conname IN ('matches_share_token_key', 'matches_share_token_nonempty_check')
	`).Scan(&shareTokenConstraints); err != nil {
		t.Fatalf("query share_token constraints: %v", err)
	}
	if shareTokenConstraints != 0 {
		t.Errorf("found %d share_token constraints, want 0", shareTokenConstraints)
	}

	var revisionCheckConstraints int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'public.matches'::regclass
		  AND contype = 'c'
		  AND conname = 'matches_revision_positive_check'
	`).Scan(&revisionCheckConstraints); err != nil {
		t.Fatalf("query revision check constraint: %v", err)
	}
	if revisionCheckConstraints != 1 {
		t.Errorf("matches_revision_positive_check constraints = %d, want 1", revisionCheckConstraints)
	}

	var sessionIDType string
	if err := pool.QueryRow(ctx, `
		SELECT data_type FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'sessions' AND column_name = 'id'
	`).Scan(&sessionIDType); err != nil {
		t.Fatalf("query sessions.id type: %v", err)
	}
	if sessionIDType != "bytea" {
		t.Errorf("sessions.id type = %q, want bytea", sessionIDType)
	}

	assertSchemaDefaults(t, pool)
	assertSchemaIndexes(t, pool)
	assertAccountConstraints(t, pool)
	assertMatchesRatingsNotificationsConstraints(t, pool)
	assertAuditEventConstraints(t, pool)
	assertGroupHardPurgeCascades(t, pool)

	runTern(t, databaseURL, "0")
	for _, table := range schemaTables {
		if tableExists(t, pool, table) {
			t.Fatalf("table %s still exists after down", table)
		}
	}

	runTern(t, databaseURL, "last")
	for _, table := range schemaTables {
		if !tableExists(t, pool, table) {
			t.Fatalf("table %s missing after second up", table)
		}
	}

	runTern(t, databaseURL, "0")
}

func TestInviteMigrationDropsInactiveAndDuplicateTokens(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	runTern(t, databaseURL, "0")
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = ternMigrate(cleanupCtx, databaseURL, "0")
	})

	runTern(t, databaseURL, "4")

	pool, err := OpenConnection(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer pool.Close()

	userID := uuid.NewString()
	mixedGroupID := uuid.NewString()
	inactiveGroupID := uuid.NewString()
	activeGroupID := uuid.NewString()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Ana')`, userID)
	execOK(t, pool, `
		INSERT INTO groups (id, created_by, name)
		VALUES ($1, $2, 'Mixed'), ($3, $2, 'Inactive'), ($4, $2, 'Active')
	`, mixedGroupID, userID, inactiveGroupID, activeGroupID)
	execOK(t, pool, `
		INSERT INTO invites (id, group_id, created_by, token, active)
		VALUES
			($1, $2, $3, 'mixed-inactive', false),
			($4, $2, $3, 'mixed-b', true),
			($5, $2, $3, 'mixed-a', true),
			($6, $7, $3, 'inactive-only', false),
			($8, $9, $3, 'single-active', true)
	`, uuid.NewString(), mixedGroupID, userID, uuid.NewString(), uuid.NewString(), uuid.NewString(), inactiveGroupID, uuid.NewString(), activeGroupID)

	runTern(t, databaseURL, "5")

	rows, err := pool.Query(ctx, `SELECT group_id::text || '/' || token FROM invites ORDER BY token`)
	if err != nil {
		t.Fatalf("query migrated invites: %v", err)
	}
	var got []string
	for rows.Next() {
		var entry string
		if err := rows.Scan(&entry); err != nil {
			t.Fatalf("scan migrated invite: %v", err)
		}
		got = append(got, entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate migrated invites: %v", err)
	}
	want := []string{mixedGroupID + "/mixed-a", activeGroupID + "/single-active"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("migrated invites = %v, want %v", got, want)
	}

	var removedColumns int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'invites'
		  AND column_name IN ('id', 'active')
	`).Scan(&removedColumns); err != nil {
		t.Fatalf("query invites columns: %v", err)
	}
	if removedColumns != 0 {
		t.Errorf("invites still has %d legacy columns, want 0", removedColumns)
	}
}

func assertSchemaDefaults(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	var uuidPKsWithDefault int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_schema = 'public' AND data_type = 'uuid'
		  AND column_name IN ('id', 'user_id', 'group_id', 'created_by', 'target_user_id')
		  AND column_default IS NOT NULL
	`).Scan(&uuidPKsWithDefault); err != nil {
		t.Fatalf("query uuid defaults: %v", err)
	}
	if uuidPKsWithDefault != 0 {
		t.Errorf("found %d uuid columns with database defaults, want 0 (UUIDs generated in app)", uuidPKsWithDefault)
	}

	type columnExpectation struct {
		table       string
		column      string
		dataType    string
		nullable    string
		defaultPart string
	}
	expectations := []columnExpectation{
		{table: "users", column: "id", dataType: "uuid", nullable: "NO"},
		{table: "users", column: "email", dataType: "text", nullable: "YES"},
		{table: "users", column: "timezone", dataType: "text", nullable: "NO", defaultPart: "'UTC'"},
		{table: "users", column: "deleted_at", dataType: "timestamp with time zone", nullable: "YES"},
		{table: "sessions", column: "id", dataType: "bytea", nullable: "NO"},
		{table: "sessions", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "sessions", column: "expires_at", dataType: "timestamp with time zone", nullable: "NO"},
		{table: "sessions", column: "last_seen_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "merge_tokens", column: "token_hash", dataType: "bytea", nullable: "NO"},
		{table: "groups", column: "settings", dataType: "jsonb", nullable: "NO", defaultPart: "'{}'"},
		{table: "memberships", column: "joined_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "invites", column: "token", dataType: "text", nullable: "NO"},
		{table: "matches", column: "group_id", dataType: "uuid", nullable: "NO"},
		{table: "matches", column: "state", dataType: "text", nullable: "NO", defaultPart: "'open'"},
		{table: "matches", column: "friendly", dataType: "boolean", nullable: "NO", defaultPart: "false"},
		{table: "matches", column: "confirmed_by", dataType: "uuid", nullable: "YES"},
		{table: "matches", column: "confirmed_at", dataType: "timestamp with time zone", nullable: "YES"},
		{table: "matches", column: "rating_applied_at", dataType: "timestamp with time zone", nullable: "YES"},
		{table: "matches", column: "revision", dataType: "bigint", nullable: "NO", defaultPart: "1"},
		{table: "match_participants", column: "group_member_at_play", dataType: "boolean", nullable: "NO"},
		{table: "matches", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "matches", column: "submitted_at", dataType: "timestamp with time zone", nullable: "YES"},
		{table: "matches", column: "valid_at", dataType: "timestamp with time zone", nullable: "YES"},
		{table: "matches", column: "score", dataType: "jsonb", nullable: "YES"},
		{table: "match_events", column: "actor_id", dataType: "uuid", nullable: "YES"},
		{table: "match_events", column: "data", dataType: "jsonb", nullable: "NO", defaultPart: "'{}'"},
		{table: "match_events", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "match_disputes", column: "id", dataType: "uuid", nullable: "NO"},
		{table: "match_disputes", column: "reason", dataType: "text", nullable: "NO", defaultPart: "''"},
		{table: "match_disputes", column: "status", dataType: "text", nullable: "NO", defaultPart: "'open'"},
		{table: "match_disputes", column: "resolution", dataType: "text", nullable: "YES"},
		{table: "match_disputes", column: "resolved_by", dataType: "uuid", nullable: "YES"},
		{table: "match_disputes", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "group_rating_seeds", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "rating_snapshots", column: "matches_played", dataType: "integer", nullable: "NO", defaultPart: "0"},
		{table: "rating_snapshots", column: "wins", dataType: "integer", nullable: "NO", defaultPart: "0"},
		{table: "rating_snapshots", column: "recent_form", dataType: "text", nullable: "NO", defaultPart: "''"},
		{table: "rating_snapshots", column: "group_id", dataType: "uuid", nullable: "NO"},
		{table: "rating_snapshots", column: "updated_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "rating_changes", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "jobs", column: "kind", dataType: "text", nullable: "NO"},
		{table: "jobs", column: "payload", dataType: "jsonb", nullable: "NO", defaultPart: "'{}'"},
		{table: "jobs", column: "status", dataType: "text", nullable: "NO", defaultPart: "'queued'"},
		{table: "jobs", column: "attempts", dataType: "integer", nullable: "NO", defaultPart: "0"},
		{table: "jobs", column: "run_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "jobs", column: "dedupe_key", dataType: "text", nullable: "YES"},
		{table: "achievements", column: "code", dataType: "text", nullable: "NO"},
		{table: "achievements", column: "criteria_type", dataType: "text", nullable: "NO"},
		{table: "achievements", column: "threshold", dataType: "integer", nullable: "NO"},
		{table: "achievements", column: "active", dataType: "boolean", nullable: "NO", defaultPart: "true"},
		{table: "user_achievements", column: "unlocked_at", dataType: "timestamp with time zone", nullable: "NO"},
		{table: "xp_ledger", column: "user_id", dataType: "uuid", nullable: "NO"},
		{table: "xp_ledger", column: "amount", dataType: "integer", nullable: "NO"},
		{table: "xp_ledger", column: "source_type", dataType: "text", nullable: "NO"},
		{table: "xp_ledger", column: "source_key", dataType: "text", nullable: "NO"},
		{table: "xp_ledger", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "slack_connections", column: "tokens", dataType: "bytea", nullable: "NO"},
		{table: "notifications", column: "match_id", dataType: "uuid", nullable: "YES"},
		{table: "notifications", column: "channel", dataType: "text", nullable: "NO"},
		{table: "notifications", column: "status", dataType: "text", nullable: "NO", defaultPart: "'pending'"},
		{table: "notifications", column: "data", dataType: "jsonb", nullable: "NO", defaultPart: "'{}'"},
		{table: "notifications", column: "read_at", dataType: "timestamp with time zone", nullable: "YES"},
		{table: "notifications", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "audit_events", column: "id", dataType: "uuid", nullable: "NO"},
		{table: "audit_events", column: "user_id", dataType: "uuid", nullable: "YES"},
		{table: "audit_events", column: "type", dataType: "text", nullable: "NO"},
		{table: "audit_events", column: "data", dataType: "jsonb", nullable: "NO", defaultPart: "'{}'"},
		{table: "audit_events", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
	}

	for _, want := range expectations {
		var dataType, nullable, columnDefault string
		if err := pool.QueryRow(ctx, `
			SELECT data_type, is_nullable, COALESCE(column_default, '')
			FROM information_schema.columns
			WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2
		`, want.table, want.column).Scan(&dataType, &nullable, &columnDefault); err != nil {
			t.Fatalf("query %s.%s: %v", want.table, want.column, err)
		}
		if dataType != want.dataType {
			t.Errorf("%s.%s data_type = %q, want %q", want.table, want.column, dataType, want.dataType)
		}
		if nullable != want.nullable {
			t.Errorf("%s.%s is_nullable = %q, want %q", want.table, want.column, nullable, want.nullable)
		}
		if want.defaultPart != "" && !strings.Contains(columnDefault, want.defaultPart) {
			t.Errorf("%s.%s default = %q, want substring %q", want.table, want.column, columnDefault, want.defaultPart)
		}
	}
}

func assertSchemaIndexes(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	expected := []string{
		"matches_group_id_created_at_idx",
		"matches_sport_format_state_idx",
		"matches_state_created_at_idx",
		"matches_state_submitted_at_idx",
		"matches_state_valid_at_idx",
		"matches_rating_unapplied_idx",
		"match_participants_user_id_idx",
		"match_events_match_id_created_at_idx",
		"match_disputes_one_open_per_match",
		"match_disputes_match_id_created_at_idx",
		"match_disputes_status_created_at_idx",
		"group_rating_seeds_group_idx",
		"rating_snapshots_group_unique",
		"rating_snapshots_group_leaderboard_idx",
		"rating_changes_match_id_idx",
		"rating_changes_user_scope_idx",
		"jobs_active_dedupe_key_unique",
		"jobs_claim_idx",
		"jobs_running_idx",
		"user_achievements_achievement_code_idx",
		"xp_ledger_user_id_created_at_idx",
		"slack_connections_group_id_key",
		"notifications_user_id_created_at_idx",
		"notifications_match_id_idx",
		"audit_events_user_id_created_at_idx",
		"audit_events_type_created_at_idx",
	}

	var count int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_indexes
		WHERE schemaname = 'public' AND indexname = ANY($1)
	`, expected).Scan(&count); err != nil {
		t.Fatalf("query expected indexes: %v", err)
	}
	if count != len(expected) {
		var missing []string
		for _, name := range expected {
			var exists bool
			if err := pool.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM pg_indexes WHERE schemaname = 'public' AND indexname = $1
				)
			`, name).Scan(&exists); err != nil {
				t.Fatalf("query index %s: %v", name, err)
			}
			if !exists {
				missing = append(missing, name)
			}
		}
		t.Errorf("found %d of %d expected indexes; missing: %v", count, len(expected), missing)
	}
}

func assertMatchesRatingsNotificationsConstraints(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	user1 := uuid.NewString()
	user2 := uuid.NewString()
	user3 := uuid.NewString()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Match User 1')`, user1)
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Match User 2')`, user2)
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Match User 3')`, user3)

	groupID := uuid.NewString()
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Match Group')`, groupID, user1)

	matchID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO matches (id, group_id, created_by, sport, format, best_of)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1)
	`, matchID, groupID, user1)
	var matchState string
	var friendly, hasCreatedAt bool
	var revision int64
	if err := pool.QueryRow(ctx, `
		SELECT state, friendly, created_at IS NOT NULL, revision FROM matches WHERE id = $1
	`, matchID).Scan(&matchState, &friendly, &hasCreatedAt, &revision); err != nil {
		t.Fatalf("query match defaults: %v", err)
	}
	if matchState != "open" || friendly || !hasCreatedAt || revision != 1 {
		t.Errorf("match defaults = state %q friendly %v has_created_at %v revision %d", matchState, friendly, hasCreatedAt, revision)
	}

	// Matches are group-only and revisions are positive.
	execFails(t, pool, `INSERT INTO matches (id, created_by, sport, format, best_of) VALUES ($1, $2, 'foosball', 'singles', 1)`, uuid.NewString(), user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of) VALUES ($1, NULL, $2, 'foosball', 'singles', 1)`, uuid.NewString(), user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of, revision) VALUES ($1, $2, $3, 'foosball', 'singles', 1, 0)`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of, revision) VALUES ($1, $2, $3, 'foosball', 'singles', 1, -1)`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `UPDATE matches SET revision = 0 WHERE id = $1`, matchID)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of) VALUES ($1, $2, $3, 'pingpong', 'singles', 1)`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of) VALUES ($1, $2, $3, 'foosball', 'triples', 1)`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, state, best_of) VALUES ($1, $2, $3, 'foosball', 'singles', 'cancelled', 1)`, uuid.NewString(), groupID, user1)
	execOK(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, state, best_of) VALUES ($1, $2, $3, 'foosball', 'singles', 'disputed', 1)`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of) VALUES ($1, $2, $3, 'foosball', 'singles', 0)`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of) VALUES ($1, $2, $3, 'foosball', 'singles', 2)`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO matches (id, group_id, created_by, sport, format, best_of) VALUES ($1, $2, $3, 'foosball', 'singles', -1)`, uuid.NewString(), groupID, user1)

	execOK(t, pool, `UPDATE matches SET score = $2::jsonb WHERE id = $1`, matchID, `{"final":[10,7]}`)
	execOK(t, pool, `UPDATE matches SET score = $2::jsonb WHERE id = $1`, matchID, `{"final":[10,7],"games":[[11,9],[11,13],[11,7]]}`)
	execFails(t, pool, `UPDATE matches SET score = $2::jsonb WHERE id = $1`, matchID, `{"final":[10]}`)
	execFails(t, pool, `UPDATE matches SET score = $2::jsonb WHERE id = $1`, matchID, `{"final":"x"}`)
	execFails(t, pool, `UPDATE matches SET score = $2::jsonb WHERE id = $1`, matchID, `{"final":[10,"7"]}`)
	execFails(t, pool, `UPDATE matches SET score = $2::jsonb WHERE id = $1`, matchID, `[10,7]`)

	// Friendly is a per-match boolean flag.
	execOK(t, pool, `
		INSERT INTO matches (id, group_id, created_by, sport, format, best_of, friendly)
		VALUES ($1, $2, $3, 'table_tennis', 'doubles', 3, true)
	`, uuid.NewString(), groupID, user1)

	execOK(t, pool, `
		INSERT INTO match_participants (match_id, user_id, side, group_member_at_play)
		VALUES ($1, $2, 'A', true)
	`, matchID, user1)
	execFails(t, pool, `
		INSERT INTO match_participants (match_id, user_id, side, group_member_at_play)
		VALUES ($1, $2, 'A', true)
	`, matchID, user1)
	execFails(t, pool, `
		INSERT INTO match_participants (match_id, user_id, side, group_member_at_play)
		VALUES ($1, $2, 'C', true)
	`, matchID, user2)
	execOK(t, pool, `
		INSERT INTO match_participants (match_id, user_id, side, group_member_at_play)
		VALUES ($1, $2, 'B', true)
	`, matchID, user2)

	eventID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO match_events (id, match_id, actor_id, type)
		VALUES ($1, $2, $3, 'created')
	`, eventID, matchID, user1)
	var eventData string
	var eventHasCreatedAt bool
	if err := pool.QueryRow(ctx, `
		SELECT data::text, created_at IS NOT NULL FROM match_events WHERE id = $1
	`, eventID).Scan(&eventData, &eventHasCreatedAt); err != nil {
		t.Fatalf("query match event defaults: %v", err)
	}
	if eventData != "{}" || !eventHasCreatedAt {
		t.Errorf("match event defaults = data %q has_created_at %v", eventData, eventHasCreatedAt)
	}
	execFails(t, pool, `
		INSERT INTO match_events (id, match_id, type) VALUES ($1, $2, 'teleported')
	`, uuid.NewString(), matchID)
	execFails(t, pool, `
		INSERT INTO match_events (id, match_id, type) VALUES ($1, $2, 'general_excluded')
	`, uuid.NewString(), matchID)
	execFails(t, pool, `
		INSERT INTO match_events (id, match_id, type, data) VALUES ($1, $2, 'shared', '[]'::jsonb)
	`, uuid.NewString(), matchID)
	execOK(t, pool, `
		INSERT INTO match_events (id, match_id, actor_id, type, data)
		VALUES ($1, $2, NULL, 'auto_validated', '{}'::jsonb)
	`, uuid.NewString(), matchID)
	execOK(t, pool, `
		INSERT INTO match_events (id, match_id, actor_id, type, data)
		VALUES ($1, $2, NULL, 'expired', '{}'::jsonb)
	`, uuid.NewString(), matchID)
	execOK(t, pool, `
		INSERT INTO match_events (id, match_id, actor_id, type, data)
		VALUES ($1, $2, $3, 'resolved', '{"resolution":"valid"}'::jsonb)
	`, uuid.NewString(), matchID, user1)
	execFails(t, pool, `
		INSERT INTO match_events (id, match_id, type) VALUES ($1, $2, 'reinstated')
	`, uuid.NewString(), matchID)

	// Dispute flags are separate from match state and allow one open dispute.
	disputeID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO match_disputes (id, match_id, opened_by, reason)
		VALUES ($1, $2, $3, 'score looked wrong')
	`, disputeID, matchID, user2)
	var disputeStatus string
	var disputeResolution *string
	if err := pool.QueryRow(ctx, `
		SELECT status, resolution FROM match_disputes WHERE id = $1
	`, disputeID).Scan(&disputeStatus, &disputeResolution); err != nil {
		t.Fatalf("query dispute defaults: %v", err)
	}
	if disputeStatus != "open" || disputeResolution != nil {
		t.Errorf("dispute defaults = status %q resolution %v", disputeStatus, disputeResolution)
	}
	execFails(t, pool, `
		INSERT INTO match_disputes (id, match_id, opened_by)
		VALUES ($1, $2, $3)
	`, uuid.NewString(), matchID, user1)
	execFails(t, pool, `
		INSERT INTO match_disputes (id, match_id, opened_by, reason)
		VALUES ($1, $2, $3, repeat('x', 501))
	`, uuid.NewString(), matchID, user1)
	execFails(t, pool, `
		INSERT INTO match_disputes (id, match_id, opened_by, status, resolution)
		VALUES ($1, $2, $3, 'resolved', 'voided')
	`, uuid.NewString(), matchID, user1)
	execFails(t, pool, `
		INSERT INTO match_disputes (id, match_id, opened_by, status, resolution, resolved_by, resolved_at)
		VALUES ($1, $2, $3, 'resolved', 'reinstated', $3, now())
	`, uuid.NewString(), matchID, user1)
	execOK(t, pool, `
		UPDATE match_disputes
		SET status = 'resolved', resolution = 'voided', resolved_by = $2, resolved_at = now()
		WHERE id = $1
	`, disputeID, user1)

	execOK(t, pool, `
		INSERT INTO group_rating_seeds (user_id, group_id, sport, format, seed)
		VALUES ($1, $2, 'foosball', 'singles', 1000)
	`, user1, groupID)
	execFails(t, pool, `
		INSERT INTO group_rating_seeds (user_id, group_id, sport, format, seed)
		VALUES ($1, $2, 'foosball', 'singles', 1050)
	`, user1, groupID)
	execFails(t, pool, `
		INSERT INTO group_rating_seeds (user_id, group_id, sport, format, seed)
		VALUES ($1, $2, 'padel', 'singles', 1000)
	`, user2, groupID)

	// Ratings are group-only: group_id is required.
	snapshotID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1000)
	`, snapshotID, user1, groupID)
	var matchesPlayed, wins int
	var recentForm string
	var snapshotHasUpdatedAt bool
	if err := pool.QueryRow(ctx, `
		SELECT matches_played, wins, recent_form, updated_at IS NOT NULL FROM rating_snapshots WHERE id = $1
	`, snapshotID).Scan(&matchesPlayed, &wins, &recentForm, &snapshotHasUpdatedAt); err != nil {
		t.Fatalf("query rating snapshot defaults: %v", err)
	}
	if matchesPlayed != 0 || wins != 0 || recentForm != "" || !snapshotHasUpdatedAt {
		t.Errorf("rating snapshot defaults = matches %d wins %d form %q has_updated_at %v", matchesPlayed, wins, recentForm, snapshotHasUpdatedAt)
	}
	execOK(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating, matches_played, wins, recent_form)
		VALUES ($1, $2, $3, 'foosball', 'doubles', 1000, 5, 4, 'WLWWL')
	`, uuid.NewString(), user1, groupID)
	execFails(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating, recent_form)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1000, 'W1')
	`, uuid.NewString(), user2, groupID)
	execFails(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating, wins)
		VALUES ($1, $2, $3, 'table_tennis', 'doubles', 1000, -1)
	`, uuid.NewString(), user2, groupID)
	execFails(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1010)
	`, uuid.NewString(), user1, groupID)
	execFails(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, sport, format, rating)
		VALUES ($1, $2, 'foosball', 'singles', 1000)
	`, uuid.NewString(), user2)
	execFails(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating, matches_played)
		VALUES ($1, $2, $3, 'table_tennis', 'singles', 1000, -1)
	`, uuid.NewString(), user2, groupID)
	execFails(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating)
		VALUES ($1, $2, $3, 'padel', 'singles', 1000)
	`, uuid.NewString(), user2, groupID)
	execFails(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating)
		VALUES ($1, $2, $3, 'foosball', 'triples', 1000)
	`, uuid.NewString(), user2, groupID)

	changeID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO rating_changes (id, match_id, user_id, group_id, sport, format, before, after)
		VALUES ($1, $2, $3, $4, 'foosball', 'singles', 1000, 1010)
	`, changeID, matchID, user1, groupID)
	execFails(t, pool, `
		INSERT INTO rating_changes (id, match_id, user_id, sport, format, before, after)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1000, 1010)
	`, uuid.NewString(), matchID, user1)
	execFails(t, pool, `
		INSERT INTO rating_changes (id, match_id, user_id, group_id, sport, format, before, after)
		VALUES ($1, $2, $3, $4, 'padel', 'singles', 1000, 1010)
	`, uuid.NewString(), matchID, user2, groupID)
	execFails(t, pool, `
		INSERT INTO rating_changes (id, match_id, user_id, group_id, sport, format, before, after)
		VALUES ($1, $2, $3, $4, 'foosball', 'triples', 1000, 1010)
	`, uuid.NewString(), matchID, user2, groupID)

	// Jobs are persisted with dedupe uniqueness for active jobs.
	jobID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO jobs (id, kind, payload, dedupe_key, run_at)
		VALUES ($1, 'rating_apply', '{"group_id":"x"}'::jsonb, 'schema-job-1', now())
	`, jobID)
	execFails(t, pool, `
		INSERT INTO jobs (id, kind, payload, dedupe_key, run_at)
		VALUES ($1, 'rating_apply', '{}'::jsonb, 'schema-job-1', now())
	`, uuid.NewString())
	execFails(t, pool, `
		INSERT INTO jobs (id, kind, payload)
		VALUES ($1, 'unknown_job', '{}'::jsonb)
	`, uuid.NewString())
	execFails(t, pool, `
		INSERT INTO jobs (id, kind, payload)
		VALUES ($1, 'match_expiry', '[]'::jsonb)
	`, uuid.NewString())

	// Achievements are seeded and unlocks are unique per player/code.
	var achievementCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM achievements WHERE active`).Scan(&achievementCount); err != nil {
		t.Fatalf("query achievements: %v", err)
	}
	if achievementCount < 5 {
		t.Errorf("active achievements = %d, want at least 5", achievementCount)
	}
	execOK(t, pool, `
		INSERT INTO user_achievements (user_id, achievement_code, unlocked_at)
		VALUES ($1, 'first_match', now())
	`, user1)
	execFails(t, pool, `
		INSERT INTO user_achievements (user_id, achievement_code, unlocked_at)
		VALUES ($1, 'first_match', now())
	`, user1)
	execFails(t, pool, `
		INSERT INTO user_achievements (user_id, achievement_code, unlocked_at)
		VALUES ($1, 'missing_code', now())
	`, user1)

	// XP ledger is append-only with idempotent source keys and compact rows.
	execOK(t, pool, `
		INSERT INTO xp_ledger (user_id, amount, source_type, source_key)
		VALUES ($1, 10, 'valid_match', $2)
	`, user1, matchID)
	execFails(t, pool, `
		INSERT INTO xp_ledger (user_id, amount, source_type, source_key)
		VALUES ($1, 10, 'valid_match', $2)
	`, user1, matchID)
	execFails(t, pool, `
		INSERT INTO xp_ledger (user_id, amount, source_type, source_key)
		VALUES ($1, 0, 'valid_match', 'zero')
	`, user1)
	execFails(t, pool, `
		INSERT INTO xp_ledger (user_id, amount, source_type, source_key)
		VALUES ($1, 10, 'invalid_source', 'x')
	`, user1)
	execOK(t, pool, `
		INSERT INTO xp_ledger (user_id, amount, source_type, source_key)
		VALUES ($1, 25, 'achievement_unlocked', 'first_match')
	`, user1)

	execOK(t, pool, `
		INSERT INTO slack_connections (id, group_id, workspace_id, channel_id, tokens)
		VALUES ($1, $2, 'T123', 'C123', $3)
	`, uuid.NewString(), groupID, []byte{1, 2, 3})
	execFails(t, pool, `
		INSERT INTO slack_connections (id, group_id, workspace_id, channel_id, tokens)
		VALUES ($1, $2, 'T123', 'C456', $3)
	`, uuid.NewString(), groupID, []byte{4, 5, 6})
	execFails(t, pool, `
		INSERT INTO slack_connections (id, group_id, workspace_id, channel_id, tokens)
		VALUES ($1, $2, 'T123', 'C123', $3)
	`, uuid.NewString(), groupID, []byte{})
	otherGroupID := uuid.NewString()
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Other Match Group')`, otherGroupID, user1)
	execOK(t, pool, `
		INSERT INTO slack_connections (id, group_id, workspace_id, channel_id, tokens)
		VALUES ($1, $2, 'T123', 'C789', $3)
	`, uuid.NewString(), otherGroupID, []byte{7, 8, 9})

	notificationID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO notifications (id, user_id, match_id, type, channel)
		VALUES ($1, $2, $3, 'match_submitted', 'in_app')
	`, notificationID, user1, matchID)
	var notificationStatus, notificationData string
	var readAtIsNull, notificationHasCreatedAt bool
	if err := pool.QueryRow(ctx, `
		SELECT status, read_at IS NULL, created_at IS NOT NULL, data::text FROM notifications WHERE id = $1
	`, notificationID).Scan(&notificationStatus, &readAtIsNull, &notificationHasCreatedAt, &notificationData); err != nil {
		t.Fatalf("query notification defaults: %v", err)
	}
	if notificationStatus != "pending" || !readAtIsNull || !notificationHasCreatedAt || notificationData != "{}" {
		t.Errorf("notification defaults = status %q read_at_null %v has_created_at %v data %q", notificationStatus, readAtIsNull, notificationHasCreatedAt, notificationData)
	}
	execFails(t, pool, `
		INSERT INTO notifications (id, user_id, type, channel, data)
		VALUES ($1, $2, 'match_submitted', 'in_app', '[]'::jsonb)
	`, uuid.NewString(), user2)
	execOK(t, pool, `
		INSERT INTO notifications (id, user_id, match_id, type, channel, status, data)
		VALUES ($1, $2, NULL, 'achievement_unlocked', 'in_app', 'sent', '{"achievement_code":"first_match"}'::jsonb)
	`, uuid.NewString(), user2)
	execFails(t, pool, `
		INSERT INTO notifications (id, user_id, type, channel)
		VALUES ($1, $2, 'match_submitted', 'email')
	`, uuid.NewString(), user2)
	execFails(t, pool, `
		INSERT INTO notifications (id, user_id, type, channel, status)
		VALUES ($1, $2, 'match_submitted', 'in_app', 'queued')
	`, uuid.NewString(), user2)
	execOK(t, pool, `UPDATE notifications SET read_at = now() WHERE id = $1`, notificationID)
}

func assertAuditEventConstraints(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	userID := uuid.NewString()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Audit User')`, userID)

	eventID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO audit_events (id, user_id, type)
		VALUES ($1, $2, 'account_deleted')
	`, eventID, userID)
	var data string
	var hasCreatedAt bool
	if err := pool.QueryRow(ctx, `
		SELECT data::text, created_at IS NOT NULL FROM audit_events WHERE id = $1
	`, eventID).Scan(&data, &hasCreatedAt); err != nil {
		t.Fatalf("query audit event defaults: %v", err)
	}
	if data != "{}" || !hasCreatedAt {
		t.Errorf("audit event defaults = data %q has_created_at %v", data, hasCreatedAt)
	}

	execOK(t, pool, `
		INSERT INTO audit_events (id, user_id, type, data)
		VALUES ($1, $2, 'account_deleted', '{"reason":"test"}'::jsonb)
	`, uuid.NewString(), userID)
	execOK(t, pool, `
		INSERT INTO audit_events (id, user_id, type)
		VALUES ($1, NULL, 'account_deleted')
	`, uuid.NewString())
	execOK(t, pool, `
		INSERT INTO audit_events (id, user_id, type, data)
		VALUES ($1, $2, 'match_voided', '{"match_id":"x"}'::jsonb)
	`, uuid.NewString(), userID)
	execOK(t, pool, `
		INSERT INTO audit_events (id, user_id, type, data)
		VALUES ($1, $2, 'match_resolved', '{"match_id":"x"}'::jsonb)
	`, uuid.NewString(), userID)
	execOK(t, pool, `
		INSERT INTO audit_events (id, user_id, type, data)
		VALUES ($1, $2, 'match_edited', '{"match_id":"x"}'::jsonb)
	`, uuid.NewString(), userID)
	execFails(t, pool, `
		INSERT INTO audit_events (id, user_id, type)
		VALUES ($1, $2, 'login_succeeded')
	`, uuid.NewString(), userID)
	execFails(t, pool, `
		INSERT INTO audit_events (id, user_id, type, data)
		VALUES ($1, $2, 'account_deleted', '[]'::jsonb)
	`, uuid.NewString(), userID)
	execFails(t, pool, `
		INSERT INTO audit_events (id, user_id, type, data)
		VALUES ($1, $2, 'account_deleted', '"text"'::jsonb)
	`, uuid.NewString(), userID)
	execFails(t, pool, `
		INSERT INTO audit_events (id, user_id, type)
		VALUES ($1, $2, 'account_deleted')
	`, uuid.NewString(), uuid.NewString())
}

func assertGroupHardPurgeCascades(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	user1 := uuid.NewString()
	user2 := uuid.NewString()
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Cascade User 1')`, user1)
	execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Cascade User 2')`, user2)

	groupID := uuid.NewString()
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Cascade Group')`, groupID, user1)
	matchID := uuid.NewString()
	execOK(t, pool, `
		INSERT INTO matches (id, group_id, created_by, sport, format, best_of)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1)
	`, matchID, groupID, user1)
	execOK(t, pool, `
		INSERT INTO match_participants (match_id, user_id, side, group_member_at_play)
		VALUES ($1, $2, 'A', true)
	`, matchID, user1)
	execOK(t, pool, `
		INSERT INTO match_events (id, match_id, actor_id, type)
		VALUES ($1, $2, $3, 'created')
	`, uuid.NewString(), matchID, user1)
	execOK(t, pool, `
		INSERT INTO group_rating_seeds (user_id, group_id, sport, format, seed)
		VALUES ($1, $2, 'foosball', 'singles', 1000)
	`, user1, groupID)
	execOK(t, pool, `
		INSERT INTO rating_snapshots (id, user_id, group_id, sport, format, rating)
		VALUES ($1, $2, $3, 'foosball', 'singles', 1000)
	`, uuid.NewString(), user1, groupID)
	execOK(t, pool, `
		INSERT INTO rating_changes (id, match_id, user_id, group_id, sport, format, before, after)
		VALUES ($1, $2, $3, $4, 'foosball', 'singles', 1000, 1016)
	`, uuid.NewString(), matchID, user1, groupID)
	execOK(t, pool, `
		INSERT INTO slack_connections (id, group_id, workspace_id, channel_id, tokens)
		VALUES ($1, $2, 'T123', 'C123', $3)
	`, uuid.NewString(), groupID, []byte{1, 2, 3})
	execOK(t, pool, `
		INSERT INTO notifications (id, user_id, match_id, type, channel)
		VALUES ($1, $2, $3, 'match_submitted', 'in_app')
	`, uuid.NewString(), user1, matchID)

	execOK(t, pool, `DELETE FROM groups WHERE id = $1`, groupID)

	checks := []struct {
		name  string
		query string
		arg   string
	}{
		{name: "matches", query: `SELECT count(*) FROM matches WHERE group_id = $1`, arg: groupID},
		{name: "match_participants", query: `SELECT count(*) FROM match_participants WHERE match_id = $1`, arg: matchID},
		{name: "match_events", query: `SELECT count(*) FROM match_events WHERE match_id = $1`, arg: matchID},
		{name: "group_rating_seeds", query: `SELECT count(*) FROM group_rating_seeds WHERE group_id = $1`, arg: groupID},
		{name: "group rating_snapshots", query: `SELECT count(*) FROM rating_snapshots WHERE group_id = $1`, arg: groupID},
		{name: "rating_changes", query: `SELECT count(*) FROM rating_changes WHERE match_id = $1`, arg: matchID},
		{name: "slack_connections", query: `SELECT count(*) FROM slack_connections WHERE group_id = $1`, arg: groupID},
		{name: "notifications", query: `SELECT count(*) FROM notifications WHERE match_id = $1`, arg: matchID},
	}
	for _, check := range checks {
		var count int
		if err := pool.QueryRow(ctx, check.query, check.arg).Scan(&count); err != nil {
			t.Fatalf("query %s after group delete: %v", check.name, err)
		}
		if count != 0 {
			t.Errorf("%s rows remain after group hard purge: %d", check.name, count)
		}
	}

}

func assertAccountConstraints(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	user1 := uuid.NewString()
	user2 := uuid.NewString()
	user3 := uuid.NewString()

	execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Ana', 'ana@example.com')`, user1)
	execFails(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Other', 'ana@example.com')`, uuid.NewString())
	execFails(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Case Duplicate', 'ANA@example.com')`, uuid.NewString())

	execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Bob', NULL)`, user2)
	execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Carol', NULL)`, user3)
	execFails(t, pool, `INSERT INTO users (id, name, timezone) VALUES ($1, 'Bad', '')`, uuid.NewString())

	identityID := uuid.NewString()
	execOK(t, pool, `INSERT INTO identities (id, user_id, provider, subject) VALUES ($1, $2, 'google', 'sub-1')`, identityID, user1)
	execFails(t, pool, `INSERT INTO identities (id, user_id, provider, subject) VALUES ($1, $2, 'google', 'sub-1')`, uuid.NewString(), user2)
	execFails(t, pool, `INSERT INTO identities (id, user_id, provider, subject) VALUES ($1, $2, 'github', 'sub-2')`, uuid.NewString(), user2)

	sessionID := make([]byte, 32)
	execOK(t, pool, `INSERT INTO sessions (id, user_id, expires_at) VALUES ($1, $2, now() + interval '1 hour')`, sessionID, user1)
	execFails(t, pool, `INSERT INTO sessions (id, user_id, expires_at) VALUES ($1, $2, now() + interval '1 hour')`, sessionID, user2)
	shortSessionID := make([]byte, 16)
	shortSessionID[0] = 1
	execFails(t, pool, `INSERT INTO sessions (id, user_id, expires_at) VALUES ($1, $2, now() + interval '1 hour')`, shortSessionID, user2)
	expiredSessionID := make([]byte, 32)
	expiredSessionID[0] = 2
	execFails(t, pool, `INSERT INTO sessions (id, user_id, expires_at) VALUES ($1, $2, now() - interval '1 hour')`, expiredSessionID, user2)

	tokenHash := make([]byte, 32)
	tokenHash[0] = 1
	execOK(t, pool, `INSERT INTO merge_tokens (id, token_hash, provider, subject, target_user_id, expires_at) VALUES ($1, $2, 'google', 'sub-merge', $3, now() + interval '10 minutes')`, uuid.NewString(), tokenHash, user1)
	execFails(t, pool, `INSERT INTO merge_tokens (id, token_hash, provider, subject, target_user_id, expires_at) VALUES ($1, $2, 'google', 'sub-merge-2', $3, now() + interval '10 minutes')`, uuid.NewString(), tokenHash, user2)
	otherHash := make([]byte, 32)
	otherHash[0] = 2
	execFails(t, pool, `INSERT INTO merge_tokens (id, token_hash, provider, subject, target_user_id, expires_at) VALUES ($1, $2, 'github', 'sub-3', $3, now() + interval '10 minutes')`, uuid.NewString(), otherHash, user2)
	expiredHash := make([]byte, 32)
	expiredHash[0] = 3
	execFails(t, pool, `INSERT INTO merge_tokens (id, token_hash, provider, subject, target_user_id, expires_at) VALUES ($1, $2, 'google', 'sub-4', $3, now() - interval '1 minute')`, uuid.NewString(), expiredHash, user2)

	groupID := uuid.NewString()
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Demo Group')`, groupID, user1)
	execFails(t, pool, `INSERT INTO groups (id, created_by, name, settings) VALUES ($1, $2, 'Bad Settings', '"not-an-object"')`, uuid.NewString(), user1)
	execFails(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Ghost Group')`, uuid.NewString(), uuid.NewString())

	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'owner')`, user1, groupID)
	execFails(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'owner')`, user2, groupID)
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'member')`, user2, groupID)
	execFails(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'member')`, user2, groupID)
	execFails(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'superadmin')`, user3, groupID)
	secondGroupID := uuid.NewString()
	execOK(t, pool, `INSERT INTO groups (id, created_by, name) VALUES ($1, $2, 'Second Group')`, secondGroupID, user3)
	execOK(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'owner')`, user3, secondGroupID)
	execFails(t, pool, `INSERT INTO memberships (user_id, group_id, role) VALUES ($1, $2, 'owner')`, user2, secondGroupID)

	execOK(t, pool, `INSERT INTO invites (group_id, created_by, token) VALUES ($1, $2, 'invite-token-1')`, groupID, user1)
	execFails(t, pool, `INSERT INTO invites (group_id, created_by, token) VALUES ($1, $2, 'invite-token-2')`, groupID, user1)
	execFails(t, pool, `INSERT INTO invites (group_id, created_by, token) VALUES ($1, $2, 'invite-token-1')`, secondGroupID, user3)
	execFails(t, pool, `INSERT INTO invites (group_id, created_by, token) VALUES ($1, $2, '')`, secondGroupID, user3)

	execOK(t, pool, `UPDATE users SET deleted_at = now(), name = 'Deleted user', email = NULL, avatar = NULL WHERE id = $1`, user1)
	var name string
	var email *string
	var deletedAt *string
	if err := pool.QueryRow(ctx, `SELECT name, email, deleted_at::text FROM users WHERE id = $1`, user1).Scan(&name, &email, &deletedAt); err != nil {
		t.Fatalf("anonymized user row was not preserved: %v", err)
	}
	if name != "Deleted user" || email != nil || deletedAt == nil {
		t.Errorf("anonymized user = name %q email %v deleted_at %v", name, email, deletedAt)
	}
}
