package db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/adrinand/tabclash-api/internal/service"
	authsvc "github.com/adrinand/tabclash-api/internal/service/auth"
	"github.com/adrinand/tabclash-api/internal/store"
)

func TestOIDCStoreIdentitiesUsersAndMergeTokens(t *testing.T) {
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
	userID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	identityID := uuid.MustParse("01900000-0000-7000-8000-000000000101")
	avatar := "https://example.com/avatar.png"

	if _, found, err := accounts.FindUserByIdentity(ctx, "google", "sub-1"); err != nil || found {
		t.Fatalf("FindUserByIdentity(before) = found %v, err %v; want false", found, err)
	}
	if _, found, err := accounts.FindUserByEmail(ctx, "ana@example.com"); err != nil || found {
		t.Fatalf("FindUserByEmail(before) = found %v, err %v; want false", found, err)
	}

	if err := accounts.CreateUserWithIdentity(ctx, userID, identityID, "Ana", "ana@example.com", &avatar, "google", "sub-1"); err != nil {
		t.Fatalf("CreateUserWithIdentity() error = %v", err)
	}
	byIdentity, found, err := accounts.FindUserByIdentity(ctx, "google", "sub-1")
	if err != nil || !found {
		t.Fatalf("FindUserByIdentity() = found %v, err %v", found, err)
	}
	if byIdentity.ID != userID || byIdentity.Name != "Ana" || byIdentity.Email == nil || *byIdentity.Email != "ana@example.com" {
		t.Errorf("FindUserByIdentity() = %+v", byIdentity)
	}
	if byIdentity.Avatar == nil || *byIdentity.Avatar != avatar {
		t.Errorf("FindUserByIdentity() avatar = %v", byIdentity.Avatar)
	}
	byEmail, found, err := accounts.FindUserByEmail(ctx, "ana@example.com")
	if err != nil || !found || byEmail.ID != userID {
		t.Errorf("FindUserByEmail() = %+v, found %v, err %v", byEmail, found, err)
	}

	mergeID := uuid.MustParse("01900000-0000-7000-8000-000000000201")
	hash := bytes.Repeat([]byte{9}, 32)
	createdAt := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	expiresAt := createdAt.Add(authsvc.MergeTokenTTL)
	if err := accounts.CreateMergeToken(ctx, mergeID, hash, "google", "new-sub", userID, createdAt, expiresAt); err != nil {
		t.Fatalf("CreateMergeToken() error = %v", err)
	}
	var (
		storedHash      []byte
		provider        string
		subject         string
		targetUserID    uuid.UUID
		storedCreatedAt time.Time
		storedExpiresAt time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT token_hash, provider, subject, target_user_id, created_at, expires_at
		FROM merge_tokens WHERE id = $1
	`, mergeID).Scan(&storedHash, &provider, &subject, &targetUserID, &storedCreatedAt, &storedExpiresAt); err != nil {
		t.Fatalf("query merge token: %v", err)
	}
	if !bytes.Equal(storedHash, hash) || provider != "google" || subject != "new-sub" || targetUserID != userID {
		t.Errorf("merge token row = hash %x provider %q subject %q target %v", storedHash, provider, subject, targetUserID)
	}
	if !storedCreatedAt.Equal(createdAt) || !storedExpiresAt.Equal(expiresAt) {
		t.Errorf("merge token times = created %v expires %v", storedCreatedAt, storedExpiresAt)
	}
	if _, found, err := accounts.FindUserByIdentity(ctx, "google", "new-sub"); err != nil || found {
		t.Errorf("merge token subject unexpectedly linked: found %v err %v", found, err)
	}

	// A concurrent duplicate identity/email must map to ErrConflict instead of
	// a raw database error, and the transaction must roll back cleanly.
	conflictErr := accounts.CreateUserWithIdentity(ctx, uuid.New(), uuid.New(), "Dup", "ana@example.com", nil, "google", "sub-dup")
	if !errors.Is(conflictErr, service.ErrConflict) {
		t.Errorf("CreateUserWithIdentity(duplicate) error = %v, want ErrConflict", conflictErr)
	}
	if _, found, err := accounts.FindUserByIdentity(ctx, "google", "sub-dup"); err != nil || found {
		t.Errorf("duplicate identity was not rolled back: found %v err %v", found, err)
	}

	mixedID := uuid.New()
	execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Mixed', 'Mixed@Example.com')`, mixedID)
	mixed, found, err := accounts.FindUserByEmail(ctx, "mixed@example.com")
	if err != nil || !found || mixed.ID != mixedID {
		t.Errorf("FindUserByEmail(mixed case) = %+v, found %v, err %v", mixed, found, err)
	}
}

func TestOIDCStoreConfirmAndDeclineMerge(t *testing.T) {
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
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	sessionExpiresAt := now.Add(time.Hour)
	newSessionID := func() []byte {
		id := uuid.New()
		return append(id[:], id[:]...)
	}
	targetID := uuid.MustParse("01900000-0000-7000-8000-000000000001")
	otherID := uuid.MustParse("01900000-0000-7000-8000-000000000002")
	deletedID := uuid.MustParse("01900000-0000-7000-8000-000000000003")
	execOK(t, pool, `
		INSERT INTO users (id, name, deleted_at) VALUES
			($1, 'Ana', NULL),
			($2, 'Ben', NULL),
			($3, 'Deleted', now())
	`, targetID, otherID, deletedID)

	countRows := func(t *testing.T, query string, args ...any) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			t.Fatalf("count query failed: %v\nquery: %s", err, query)
		}
		return count
	}
	identityOwner := func(t *testing.T, provider, subject string) (uuid.UUID, bool) {
		t.Helper()
		var owner uuid.UUID
		err := pool.QueryRow(ctx, `
			SELECT user_id FROM identities WHERE provider = $1 AND subject = $2
		`, provider, subject).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, false
		}
		if err != nil {
			t.Fatalf("query identity owner: %v", err)
		}
		return owner, true
	}
	createToken := func(t *testing.T, tokenHash []byte, provider, subject string, target uuid.UUID, expiresAt time.Time) {
		t.Helper()
		if err := accounts.CreateMergeToken(ctx, uuid.New(), tokenHash, provider, subject, target, now, expiresAt); err != nil {
			t.Fatalf("CreateMergeToken() error = %v", err)
		}
	}

	t.Run("missing token hash", func(t *testing.T) {
		hash := bytes.Repeat([]byte{90}, 32)
		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, newSessionID(), sessionExpiresAt); !errors.Is(err, service.ErrValidation) {
			t.Fatalf("ConfirmMerge(unknown) error = %v, want ErrValidation", err)
		}
		if err := accounts.DeclineMerge(ctx, hash, now); !errors.Is(err, service.ErrValidation) {
			t.Fatalf("DeclineMerge(unknown) error = %v, want ErrValidation", err)
		}
	})

	t.Run("confirm attaches once and consumes token", func(t *testing.T) {
		hash := bytes.Repeat([]byte{1}, 32)
		createToken(t, hash, "slack", "slack-sub", targetID, now.Add(authsvc.MergeTokenTTL))
		identityID := uuid.New()

		sessionID := newSessionID()
		gotUserID, err := accounts.ConfirmMerge(ctx, hash, identityID, now, sessionID, sessionExpiresAt)
		if err != nil {
			t.Fatalf("ConfirmMerge() error = %v", err)
		}
		if gotUserID != targetID {
			t.Errorf("ConfirmMerge() user = %v, want %v", gotUserID, targetID)
		}
		owner, ok := identityOwner(t, "slack", "slack-sub")
		if !ok || owner != targetID {
			t.Errorf("identity owner = %v (linked %v), want %v", owner, ok, targetID)
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 0 {
			t.Error("confirmed merge token was not deleted")
		}
		if countRows(t, `SELECT count(*) FROM sessions WHERE id = $1 AND user_id = $2`, sessionID, targetID) != 1 {
			t.Error("confirmed merge session was not created in the same transaction")
		}

		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, newSessionID(), sessionExpiresAt); !errors.Is(err, service.ErrValidation) {
			t.Fatalf("replayed ConfirmMerge() error = %v, want ErrValidation", err)
		}
		if countRows(t, `SELECT count(*) FROM identities WHERE provider = 'slack' AND subject = 'slack-sub'`) != 1 {
			t.Error("replayed confirm created a duplicate identity")
		}
		if err := accounts.DeclineMerge(ctx, hash, now); !errors.Is(err, service.ErrValidation) {
			t.Errorf("DeclineMerge(consumed token) error = %v, want ErrValidation", err)
		}
	})

	t.Run("decline discards token without attaching identity", func(t *testing.T) {
		hash := bytes.Repeat([]byte{2}, 32)
		createToken(t, hash, "google", "google-decline", targetID, now.Add(authsvc.MergeTokenTTL))

		if err := accounts.DeclineMerge(ctx, hash, now); err != nil {
			t.Fatalf("DeclineMerge() error = %v", err)
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 0 {
			t.Error("declined merge token was not deleted")
		}
		if _, ok := identityOwner(t, "google", "google-decline"); ok {
			t.Error("decline attached an identity")
		}
		if err := accounts.DeclineMerge(ctx, hash, now); !errors.Is(err, service.ErrValidation) {
			t.Errorf("replayed DeclineMerge() error = %v, want ErrValidation", err)
		}
		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, newSessionID(), sessionExpiresAt); !errors.Is(err, service.ErrValidation) {
			t.Errorf("ConfirmMerge(declined token) error = %v, want ErrValidation", err)
		}
		if _, ok := identityOwner(t, "google", "google-decline"); ok {
			t.Error("confirm of declined token attached an identity")
		}
	})

	t.Run("expired token preserved and rejected", func(t *testing.T) {
		hash := bytes.Repeat([]byte{3}, 32)
		createdAt := now.Add(-authsvc.MergeTokenTTL - time.Minute)
		expiresAt := now.Add(-time.Minute)
		if err := accounts.CreateMergeToken(ctx, uuid.New(), hash, "google", "google-expired", targetID, createdAt, expiresAt); err != nil {
			t.Fatalf("CreateMergeToken(expired) error = %v", err)
		}
		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, newSessionID(), sessionExpiresAt); !errors.Is(err, service.ErrValidation) {
			t.Fatalf("ConfirmMerge(expired) error = %v, want ErrValidation", err)
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 1 {
			t.Error("expired confirm deleted the token instead of rolling back")
		}
		if _, ok := identityOwner(t, "google", "google-expired"); ok {
			t.Error("expired confirm attached an identity")
		}
		if err := accounts.DeclineMerge(ctx, hash, now); !errors.Is(err, service.ErrValidation) {
			t.Fatalf("DeclineMerge(expired) error = %v, want ErrValidation", err)
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 1 {
			t.Error("expired decline deleted the token")
		}
	})

	t.Run("valid before expiry", func(t *testing.T) {
		hash := bytes.Repeat([]byte{4}, 32)
		createToken(t, hash, "slack", "slack-fresh", targetID, now.Add(time.Minute))
		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now.Add(59*time.Second), newSessionID(), now.Add(59*time.Second+time.Hour)); err != nil {
			t.Fatalf("ConfirmMerge(before expiry) error = %v", err)
		}
		owner, ok := identityOwner(t, "slack", "slack-fresh")
		if !ok || owner != targetID {
			t.Errorf("fresh identity owner = %v (linked %v), want %v", owner, ok, targetID)
		}
	})

	t.Run("deleted target rejected and token rolled back", func(t *testing.T) {
		hash := bytes.Repeat([]byte{5}, 32)
		createToken(t, hash, "google", "google-deleted-target", deletedID, now.Add(authsvc.MergeTokenTTL))
		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, newSessionID(), sessionExpiresAt); !errors.Is(err, service.ErrValidation) {
			t.Fatalf("ConfirmMerge(deleted target) error = %v, want ErrValidation", err)
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 1 {
			t.Error("deleted-target confirm did not roll back token deletion")
		}
		if _, ok := identityOwner(t, "google", "google-deleted-target"); ok {
			t.Error("deleted-target confirm attached an identity")
		}
	})

	t.Run("conflicting identity rejected and token rolled back", func(t *testing.T) {
		execOK(t, pool, `
			INSERT INTO identities (id, user_id, provider, subject)
			VALUES ($1, $2, 'slack', 'slack-conflict')
		`, uuid.New(), otherID)
		hash := bytes.Repeat([]byte{6}, 32)
		createToken(t, hash, "slack", "slack-conflict", targetID, now.Add(authsvc.MergeTokenTTL))

		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, newSessionID(), sessionExpiresAt); !errors.Is(err, service.ErrConflict) {
			t.Fatalf("ConfirmMerge(conflict) error = %v, want ErrConflict", err)
		}
		owner, ok := identityOwner(t, "slack", "slack-conflict")
		if !ok || owner != otherID {
			t.Errorf("identity owner after conflict = %v (linked %v), want %v", owner, ok, otherID)
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 1 {
			t.Error("conflicting confirm did not roll back token deletion")
		}
	})

	t.Run("identity already linked to target is accepted", func(t *testing.T) {
		execOK(t, pool, `
			INSERT INTO identities (id, user_id, provider, subject)
			VALUES ($1, $2, 'slack', 'slack-same')
		`, uuid.New(), targetID)
		hash := bytes.Repeat([]byte{7}, 32)
		createToken(t, hash, "slack", "slack-same", targetID, now.Add(authsvc.MergeTokenTTL))
		newIdentityID := uuid.New()

		if _, err := accounts.ConfirmMerge(ctx, hash, newIdentityID, now, newSessionID(), sessionExpiresAt); err != nil {
			t.Fatalf("ConfirmMerge(same identity) error = %v", err)
		}
		if countRows(t, `SELECT count(*) FROM identities WHERE provider = 'slack' AND subject = 'slack-same'`) != 1 {
			t.Error("same-identity confirm created a duplicate identity row")
		}
		if countRows(t, `SELECT count(*) FROM identities WHERE id = $1`, newIdentityID) != 0 {
			t.Error("same-identity confirm inserted the new identity row")
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 0 {
			t.Error("same-identity confirm left token behind")
		}
	})

	t.Run("session insert failure rolls back token and identity", func(t *testing.T) {
		hash := bytes.Repeat([]byte{9}, 32)
		createToken(t, hash, "google", "google-session-failure", targetID, now.Add(authsvc.MergeTokenTTL))

		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, []byte("too-short"), sessionExpiresAt); err == nil {
			t.Fatal("ConfirmMerge(invalid session) error = nil, want failure")
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 1 {
			t.Error("failed session insert consumed the merge token")
		}
		if _, ok := identityOwner(t, "google", "google-session-failure"); ok {
			t.Error("failed session insert attached the identity")
		}

		sessionID := newSessionID()
		if _, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, sessionID, sessionExpiresAt); err != nil {
			t.Fatalf("ConfirmMerge(after rollback) error = %v", err)
		}
		owner, ok := identityOwner(t, "google", "google-session-failure")
		if !ok || owner != targetID {
			t.Errorf("identity owner after retry = %v (linked %v), want %v", owner, ok, targetID)
		}
		if countRows(t, `SELECT count(*) FROM sessions WHERE id = $1`, sessionID) != 1 {
			t.Error("retried confirmation did not create its session")
		}
	})

	t.Run("delete racing confirm leaves account deleted and no identity or session", func(t *testing.T) {
		raceNow := now.Add(2 * time.Hour)
		for i := range 10 {
			raceUserID := uuid.New()
			execOK(t, pool, `INSERT INTO users (id, name, email) VALUES ($1, 'Racer', $2)`, raceUserID, fmt.Sprintf("racer-%d@example.com", i))
			hash := bytes.Repeat([]byte{byte(100 + i)}, 32)
			createToken(t, hash, "google", fmt.Sprintf("race-sub-%d", i), raceUserID, raceNow.Add(authsvc.MergeTokenTTL))

			start := make(chan struct{})
			var wg sync.WaitGroup
			confirmResult := make(chan error, 1)
			deleteResult := make(chan error, 1)

			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), raceNow, newSessionID(), raceNow.Add(time.Hour))
				confirmResult <- err
			}()
			go func() {
				defer wg.Done()
				<-start
				deleteResult <- accounts.DeleteAccount(ctx, raceUserID, raceNow, uuid.New())
			}()
			close(start)
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("iteration %d: confirm/delete race deadlocked", i)
			}

			confirmErr := <-confirmResult
			if deleteErr := <-deleteResult; deleteErr != nil {
				t.Fatalf("iteration %d: DeleteAccount() error = %v", i, deleteErr)
			}
			if confirmErr != nil && !errors.Is(confirmErr, service.ErrValidation) {
				t.Errorf("iteration %d: ConfirmMerge() error = %v, want nil or ErrValidation", i, confirmErr)
			}
			var deletedAt *time.Time
			if err := pool.QueryRow(ctx, `SELECT deleted_at FROM users WHERE id = $1`, raceUserID).Scan(&deletedAt); err != nil {
				t.Fatalf("iteration %d: query deleted_at: %v", i, err)
			}
			if deletedAt == nil {
				t.Errorf("iteration %d: raced user was not deleted", i)
			}
			if countRows(t, `SELECT count(*) FROM identities WHERE user_id = $1`, raceUserID) != 0 {
				t.Errorf("iteration %d: raced deletion left an identity", i)
			}
			if countRows(t, `SELECT count(*) FROM sessions WHERE user_id = $1`, raceUserID) != 0 {
				t.Errorf("iteration %d: raced deletion left a session", i)
			}
			if countRows(t, `SELECT count(*) FROM merge_tokens WHERE target_user_id = $1`, raceUserID) != 0 {
				t.Errorf("iteration %d: raced deletion left a merge token", i)
			}
			if countRows(t, `SELECT count(*) FROM audit_events WHERE user_id = $1 AND type = 'account_deleted'`, raceUserID) != 1 {
				t.Errorf("iteration %d: raced deletion audit event count != 1", i)
			}
		}
	})

	t.Run("concurrent confirmation succeeds exactly once", func(t *testing.T) {
		hash := bytes.Repeat([]byte{8}, 32)
		createToken(t, hash, "slack", "slack-race", otherID, now.Add(authsvc.MergeTokenTTL))

		type result struct {
			userID uuid.UUID
			err    error
		}
		start := make(chan struct{})
		results := make(chan result, 2)
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				userID, err := accounts.ConfirmMerge(ctx, hash, uuid.New(), now, newSessionID(), sessionExpiresAt)
				results <- result{userID: userID, err: err}
			}()
		}
		close(start)
		wg.Wait()
		close(results)

		successes, validationFailures := 0, 0
		for got := range results {
			switch {
			case got.err == nil:
				successes++
				if got.userID != otherID {
					t.Errorf("concurrent success user = %v, want %v", got.userID, otherID)
				}
			case errors.Is(got.err, service.ErrValidation):
				validationFailures++
			default:
				t.Errorf("concurrent ConfirmMerge() unexpected error = %v", got.err)
			}
		}
		if successes != 1 || validationFailures != 1 {
			t.Fatalf("concurrent results = %d successes, %d validation failures; want 1/1", successes, validationFailures)
		}
		if countRows(t, `SELECT count(*) FROM identities WHERE provider = 'slack' AND subject = 'slack-race'`) != 1 {
			t.Error("concurrent confirm created wrong identity count")
		}
		if countRows(t, `SELECT count(*) FROM merge_tokens WHERE token_hash = $1`, hash) != 0 {
			t.Error("concurrent confirm left token behind")
		}
	})
}
