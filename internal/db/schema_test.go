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

var accountsGroupsTables = []string{
	"users",
	"identities",
	"sessions",
	"merge_tokens",
	"groups",
	"memberships",
	"invites",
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

func TestAccountsGroupsSchema(t *testing.T) {
	databaseURL := requireTestDatabaseURL(t)
	ctx := context.Background()

	pool, err := Open(ctx, databaseURL)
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

	for _, table := range accountsGroupsTables {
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
	assertAccountConstraints(t, pool)

	runTern(t, databaseURL, "0")
	for _, table := range accountsGroupsTables {
		if tableExists(t, pool, table) {
			t.Fatalf("table %s still exists after down", table)
		}
	}

	runTern(t, databaseURL, "last")
	for _, table := range accountsGroupsTables {
		if !tableExists(t, pool, table) {
			t.Fatalf("table %s missing after second up", table)
		}
	}

	runTern(t, databaseURL, "0")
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
		{table: "users", column: "leaderboard_opt_in", dataType: "boolean", nullable: "NO", defaultPart: "false"},
		{table: "users", column: "general_board_status", dataType: "text", nullable: "NO", defaultPart: "'eligible'"},
		{table: "users", column: "is_platform_admin", dataType: "boolean", nullable: "NO", defaultPart: "false"},
		{table: "users", column: "deleted_at", dataType: "timestamp with time zone", nullable: "YES"},
		{table: "sessions", column: "id", dataType: "bytea", nullable: "NO"},
		{table: "sessions", column: "created_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "sessions", column: "expires_at", dataType: "timestamp with time zone", nullable: "NO"},
		{table: "sessions", column: "last_seen_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "merge_tokens", column: "token_hash", dataType: "bytea", nullable: "NO"},
		{table: "groups", column: "settings", dataType: "jsonb", nullable: "NO", defaultPart: "'{}'"},
		{table: "memberships", column: "joined_at", dataType: "timestamp with time zone", nullable: "NO", defaultPart: "now()"},
		{table: "invites", column: "active", dataType: "boolean", nullable: "NO", defaultPart: "true"},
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

func assertAccountConstraints(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	user1 := uuid.NewString()
	user2 := uuid.NewString()
	user3 := uuid.NewString()

	execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Ana', 'ana@example.com')`, user1)
	execFails(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Other', 'ana@example.com')`, uuid.NewString())

	execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Bob', NULL)`, user2)
	execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Carol', NULL)`, user3)
	execFails(t, pool, `INSERT INTO users (id, name, general_board_status) VALUES ($1, 'Bad', 'unknown')`, uuid.NewString())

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

	execOK(t, pool, `INSERT INTO invites (id, group_id, created_by, token) VALUES ($1, $2, $3, 'invite-token-1')`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO invites (id, group_id, created_by, token) VALUES ($1, $2, $3, 'invite-token-1')`, uuid.NewString(), groupID, user1)
	execFails(t, pool, `INSERT INTO invites (id, group_id, created_by, token) VALUES ($1, $2, $3, '')`, uuid.NewString(), groupID, user1)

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
