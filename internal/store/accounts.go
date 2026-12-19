package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adrinand/tabclash-api/internal/service"
)

// AccountsStore persists users, identities, sessions, merge tokens, and
// account preferences.
type AccountsStore struct {
	db DBTX
	tx *TxRunner
}

// NewAccountsStore constructs an AccountsStore over pool.
func NewAccountsStore(pool *pgxpool.Pool) *AccountsStore {
	return &AccountsStore{db: pool, tx: NewTxRunner(pool)}
}

// CreateSession inserts a session row with the token hash as its id.
func (s *AccountsStore) CreateSession(ctx context.Context, id []byte, userID uuid.UUID, createdAt, expiresAt time.Time) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO sessions (id, user_id, created_at, last_seen_at, expires_at)
		VALUES ($1, $2, $3, $3, $4)
	`, id, userID, createdAt, expiresAt)
	return err
}

// GetSessionUser resolves a live session and its user. Expired, missing, or
// anonymized-user sessions are reported as service.ErrUnauthenticated.
func (s *AccountsStore) GetSessionUser(ctx context.Context, id []byte, now time.Time) (service.SessionUser, error) {
	var (
		resolved service.SessionUser
		email    pgtype.Text
		avatar   pgtype.Text
	)
	err := s.db.QueryRow(ctx, `
		SELECT
			s.id, s.user_id, s.created_at, s.expires_at, s.last_seen_at,
			u.id, u.name, u.email, u.avatar, u.leaderboard_opt_in, u.general_board_status, u.is_platform_admin
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.id = $1 AND s.expires_at > $2 AND u.deleted_at IS NULL
	`, id, now).Scan(
		&resolved.Session.ID,
		&resolved.Session.UserID,
		&resolved.Session.CreatedAt,
		&resolved.Session.ExpiresAt,
		&resolved.Session.LastSeenAt,
		&resolved.User.ID,
		&resolved.User.Name,
		&email,
		&avatar,
		&resolved.User.LeaderboardOptIn,
		&resolved.User.GeneralBoardStatus,
		&resolved.User.IsPlatformAdmin,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return service.SessionUser{}, service.ErrUnauthenticated
		}
		return service.SessionUser{}, err
	}
	if email.Valid {
		value := email.String
		resolved.User.Email = &value
	}
	if avatar.Valid {
		value := avatar.String
		resolved.User.Avatar = &value
	}
	return resolved, nil
}

// TouchSession slides a live session's last_seen_at and expires_at.
func (s *AccountsStore) TouchSession(ctx context.Context, id []byte, lastSeenAt, expiresAt, now time.Time) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE sessions
		SET last_seen_at = $2, expires_at = $3
		WHERE id = $1 AND expires_at > $4
	`, id, lastSeenAt, expiresAt, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return service.ErrUnauthenticated
	}
	return nil
}

// DeleteSession deletes one session by token hash.
func (s *AccountsStore) DeleteSession(ctx context.Context, id []byte) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, id)
	return err
}

// DeleteSessionsForUser deletes every session owned by userID.
func (s *AccountsStore) DeleteSessionsForUser(ctx context.Context, userID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID)
	return err
}

func scanUser(row pgx.Row) (service.User, error) {
	var (
		user   service.User
		email  pgtype.Text
		avatar pgtype.Text
	)
	err := row.Scan(
		&user.ID,
		&user.Name,
		&email,
		&avatar,
		&user.LeaderboardOptIn,
		&user.GeneralBoardStatus,
		&user.IsPlatformAdmin,
	)
	if err != nil {
		return service.User{}, err
	}
	if email.Valid {
		value := email.String
		user.Email = &value
	}
	if avatar.Valid {
		value := avatar.String
		user.Avatar = &value
	}
	return user, nil
}

// GetAccount loads the user and linked identities, without placement progress.
func (s *AccountsStore) GetAccount(ctx context.Context, userID uuid.UUID) (service.User, []service.Identity, error) {
	user, err := scanUser(s.db.QueryRow(ctx, `
		SELECT id, name, email, avatar, leaderboard_opt_in, general_board_status, is_platform_admin
		FROM users
		WHERE id = $1 AND deleted_at IS NULL
	`, userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return service.User{}, nil, service.ErrUnauthenticated
		}
		return service.User{}, nil, err
	}

	rows, err := s.db.Query(ctx, `
		SELECT provider FROM identities WHERE user_id = $1 ORDER BY provider
	`, userID)
	if err != nil {
		return service.User{}, nil, err
	}
	defer rows.Close()

	identities := make([]service.Identity, 0)
	for rows.Next() {
		var identity service.Identity
		if err := rows.Scan(&identity.Provider); err != nil {
			return service.User{}, nil, err
		}
		identities = append(identities, identity)
	}
	if err := rows.Err(); err != nil {
		return service.User{}, nil, err
	}
	return user, identities, nil
}

// UpdateLeaderboardOptIn persists only the user's opt-in flag. It never
// touches rating rows or triggers a rating recompute.
func (s *AccountsStore) UpdateLeaderboardOptIn(ctx context.Context, userID uuid.UUID, optIn bool) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE users
		SET leaderboard_opt_in = $2
		WHERE id = $1 AND deleted_at IS NULL
	`, userID, optIn)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return service.ErrUnauthenticated
	}
	return nil
}

// FindUserByIdentity returns the user linked to provider+subject.
func (s *AccountsStore) FindUserByIdentity(ctx context.Context, provider, subject string) (service.User, bool, error) {
	user, err := scanUser(s.db.QueryRow(ctx, `
		SELECT u.id, u.name, u.email, u.avatar, u.leaderboard_opt_in, u.general_board_status, u.is_platform_admin
		FROM identities i
		JOIN users u ON u.id = i.user_id
		WHERE i.provider = $1 AND i.subject = $2 AND u.deleted_at IS NULL
	`, provider, subject))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return service.User{}, false, nil
		}
		return service.User{}, false, err
	}
	return user, true, nil
}

// FindUserByEmail returns the non-deleted user with email.
func (s *AccountsStore) FindUserByEmail(ctx context.Context, email string) (service.User, bool, error) {
	user, err := scanUser(s.db.QueryRow(ctx, `
		SELECT id, name, email, avatar, leaderboard_opt_in, general_board_status, is_platform_admin
		FROM users
		WHERE lower(email) = lower($1) AND deleted_at IS NULL
	`, email))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return service.User{}, false, nil
		}
		return service.User{}, false, err
	}
	return user, true, nil
}

// CreateUserWithIdentity inserts a new user and its provider identity
// atomically. Unique-violation races are returned as service.ErrConflict.
func (s *AccountsStore) CreateUserWithIdentity(ctx context.Context, userID, identityID uuid.UUID, name, email string, avatar *string, provider, subject string) error {
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		if _, err := db.Exec(ctx, `
			INSERT INTO users (id, name, email, avatar)
			VALUES ($1, $2, $3, $4)
		`, userID, name, email, avatar); err != nil {
			return err
		}
		_, err := db.Exec(ctx, `
			INSERT INTO identities (id, user_id, provider, subject)
			VALUES ($1, $2, $3, $4)
		`, identityID, userID, provider, subject)
		return err
	})
	if err != nil && isUniqueViolation(err) {
		return service.ErrConflict
	}
	return err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// CreateMergeToken stores a hashed pending merge token.
func (s *AccountsStore) CreateMergeToken(ctx context.Context, id uuid.UUID, tokenHash []byte, provider, subject string, targetUserID uuid.UUID, createdAt, expiresAt time.Time) error {
	_, err := s.db.Exec(ctx, `
		INSERT INTO merge_tokens (id, token_hash, provider, subject, target_user_id, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, id, tokenHash, provider, subject, targetUserID, expiresAt, createdAt)
	return err
}

// ConfirmMerge atomically validates and consumes a pending merge token,
// attaches the bound identity to the target account exactly once, and creates
// the session. Used tokens, expired tokens, deleted targets, and identities
// already attached to another account are rejected; any session insert
// failure rolls back the identity and token changes.
func (s *AccountsStore) ConfirmMerge(ctx context.Context, tokenHash []byte, identityID uuid.UUID, now time.Time, sessionID []byte, sessionExpiresAt time.Time) (uuid.UUID, error) {
	var targetUserID uuid.UUID
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var (
			tokenID   uuid.UUID
			provider  string
			subject   string
			targetID  uuid.UUID
			expiresAt time.Time
		)
		err := db.QueryRow(ctx, `
			SELECT id, provider, subject, target_user_id, expires_at
			FROM merge_tokens
			WHERE token_hash = $1
			FOR UPDATE
		`, tokenHash).Scan(&tokenID, &provider, &subject, &targetID, &expiresAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrValidation
			}
			return err
		}
		if !now.Before(expiresAt) {
			return fmt.Errorf("%w: merge token expired", service.ErrValidation)
		}

		var deletedAt *time.Time
		err = db.QueryRow(ctx, `
			SELECT deleted_at
			FROM users
			WHERE id = $1
			FOR SHARE
		`, targetID).Scan(&deletedAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrValidation
			}
			return err
		}
		if deletedAt != nil {
			return service.ErrValidation
		}

		tag, err := db.Exec(ctx, `
			INSERT INTO identities (id, user_id, provider, subject)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (provider, subject) DO NOTHING
		`, identityID, targetID, provider, subject)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var existingUserID uuid.UUID
			if err := db.QueryRow(ctx, `
				SELECT user_id FROM identities WHERE provider = $1 AND subject = $2
			`, provider, subject).Scan(&existingUserID); err != nil {
				return err
			}
			if existingUserID != targetID {
				return service.ErrConflict
			}
		}

		tag, err = db.Exec(ctx, `DELETE FROM merge_tokens WHERE id = $1`, tokenID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return service.ErrValidation
		}

		if _, err := db.Exec(ctx, `
			INSERT INTO sessions (id, user_id, created_at, last_seen_at, expires_at)
			VALUES ($1, $2, $3, $3, $4)
		`, sessionID, targetID, now, sessionExpiresAt); err != nil {
			return err
		}
		targetUserID = targetID
		return nil
	})
	if err != nil {
		return uuid.Nil, err
	}
	return targetUserID, nil
}

// DeclineMerge consumes a valid merge token without attaching its identity.
func (s *AccountsStore) DeclineMerge(ctx context.Context, tokenHash []byte, now time.Time) error {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM merge_tokens
		WHERE token_hash = $1 AND expires_at > $2
	`, tokenHash, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return service.ErrValidation
	}
	return nil
}

// DeleteAccount anonymizes a user, purges identities, sessions and pending
// merge tokens, and records an audit event atomically. Matches, participants,
// rating data, and group history are left untouched.
func (s *AccountsStore) DeleteAccount(ctx context.Context, userID uuid.UUID, deletedAt time.Time, auditEventID uuid.UUID) error {
	return s.tx.WithTx(ctx, func(db DBTX) error {
		// Purge merge tokens before locking the user row. Merge confirmation
		// locks the token before the user; matching that order avoids a
		// deadlock when deletion and confirmation race. Missing or already
		// deleted users still return ErrUnauthenticated and roll back this
		// delete.
		if _, err := db.Exec(ctx, `DELETE FROM merge_tokens WHERE target_user_id = $1`, userID); err != nil {
			return err
		}

		tag, err := db.Exec(ctx, `
			UPDATE users
			SET deleted_at = $2, name = 'Deleted user', email = NULL, avatar = NULL
			WHERE id = $1 AND deleted_at IS NULL
		`, userID, deletedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return service.ErrUnauthenticated
		}

		if _, err := db.Exec(ctx, `DELETE FROM identities WHERE user_id = $1`, userID); err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
			return err
		}

		_, err = db.Exec(ctx, `
			INSERT INTO audit_events (id, user_id, type, data, created_at)
			VALUES ($1, $2, 'account_deleted', '{"reason":"self_service"}'::jsonb, $3)
		`, auditEventID, userID, deletedAt)
		return err
	})
}
