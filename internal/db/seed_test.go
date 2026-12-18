package db

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSeedIsIdempotent(t *testing.T) {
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

	seedSQL, err := os.ReadFile("../../scripts/seed.sql")
	if err != nil {
		t.Fatalf("read scripts/seed.sql: %v", err)
	}

	for run := 1; run <= 2; run++ {
		for _, statement := range strings.Split(string(seedSQL), ";") {
			statement = strings.TrimSpace(statement)
			if statement == "" {
				continue
			}
			if _, err := pool.Exec(ctx, statement); err != nil {
				t.Fatalf("seed run %d failed: %v\nstatement: %s", run, err, statement)
			}
		}
	}

	const groupID = "01900000-0000-7000-8000-000000000101"
	var seededUsers, owners, admins, members, invites int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM users WHERE id IN (
			'01900000-0000-7000-8000-000000000001',
			'01900000-0000-7000-8000-000000000002',
			'01900000-0000-7000-8000-000000000003',
			'01900000-0000-7000-8000-000000000004'
		)
	`).Scan(&seededUsers); err != nil {
		t.Fatalf("count seeded users: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT
			count(*) FILTER (WHERE role = 'owner'),
			count(*) FILTER (WHERE role = 'admin'),
			count(*) FILTER (WHERE role = 'member')
		FROM memberships WHERE group_id = $1
	`, groupID).Scan(&owners, &admins, &members); err != nil {
		t.Fatalf("count seeded memberships: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM invites WHERE group_id = $1 AND token = 'local-dev-invite' AND active
	`, groupID).Scan(&invites); err != nil {
		t.Fatalf("count seeded invites: %v", err)
	}

	if seededUsers != 4 {
		t.Errorf("seeded users = %d, want 4", seededUsers)
	}
	if owners != 1 || admins != 1 || members != 1 {
		t.Errorf("seeded memberships = owner %d, admin %d, member %d; want 1 each", owners, admins, members)
	}
	if invites != 1 {
		t.Errorf("seeded active invites = %d, want 1", invites)
	}
}
