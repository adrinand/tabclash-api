package db

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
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
	expiresAt := createdAt.Add(service.MergeTokenTTL)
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
