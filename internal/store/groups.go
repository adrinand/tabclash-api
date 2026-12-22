package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

// GroupsStore persists groups, memberships, and invite links.
type GroupsStore struct {
	db DBTX
	tx *TxRunner
}

// NewGroupsStore constructs a GroupsStore over pool.
func NewGroupsStore(pool *pgxpool.Pool) *GroupsStore {
	return &GroupsStore{db: pool, tx: NewTxRunner(pool)}
}

// CreateGroup inserts a group, its owner membership, and its invite token
// atomically.
func (s *GroupsStore) CreateGroup(ctx context.Context, groupID, createdBy uuid.UUID, name, description string, settings groups.GroupSettings, inviteToken string) error {
	raw, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return s.tx.WithTx(ctx, func(db DBTX) error {
		if _, err := db.Exec(ctx, `
			INSERT INTO groups (id, created_by, name, description, settings)
			VALUES ($1, $2, $3, $4, $5)
		`, groupID, createdBy, name, description, raw); err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO memberships (user_id, group_id, role)
			VALUES ($1, $2, 'owner')
		`, createdBy, groupID); err != nil {
			return err
		}
		_, err := db.Exec(ctx, `
			INSERT INTO invites (group_id, created_by, token)
			VALUES ($1, $2, $3)
		`, groupID, createdBy, inviteToken)
		return err
	})
}

// ListGroupsForUser lists the user's live groups ordered by join time.
func (s *GroupsStore) ListGroupsForUser(ctx context.Context, userID uuid.UUID) ([]groups.GroupSummary, error) {
	rows, err := s.db.Query(ctx, `
		SELECT g.id, g.name, g.description, m.role
		FROM memberships m
		JOIN groups g ON g.id = m.group_id
		WHERE m.user_id = $1 AND g.deleted_at IS NULL
		ORDER BY m.joined_at, g.name
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	summaries := make([]groups.GroupSummary, 0)
	for rows.Next() {
		var group groups.GroupSummary
		if err := rows.Scan(&group.ID, &group.Name, &group.Description, &group.Role); err != nil {
			return nil, err
		}
		summaries = append(summaries, group)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return summaries, nil
}

// GetGroup loads a live group without a caller role.
func (s *GroupsStore) GetGroup(ctx context.Context, groupID uuid.UUID) (groups.Group, error) {
	var (
		group groups.Group
		raw   []byte
	)
	err := s.db.QueryRow(ctx, `
		SELECT id, name, description, settings
		FROM groups
		WHERE id = $1 AND deleted_at IS NULL
	`, groupID).Scan(&group.ID, &group.Name, &group.Description, &raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return groups.Group{}, service.ErrNotFound
		}
		return groups.Group{}, err
	}
	settings, err := decodeSettings(raw)
	if err != nil {
		return groups.Group{}, err
	}
	group.Settings = settings
	return group, nil
}

// UpdateGroup persists a group's name, description, and settings.
func (s *GroupsStore) UpdateGroup(ctx context.Context, groupID uuid.UUID, name, description string, settings groups.GroupSettings) error {
	raw, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	tag, err := s.db.Exec(ctx, `
		UPDATE groups
		SET name = $2, description = $3, settings = $4
		WHERE id = $1 AND deleted_at IS NULL
	`, groupID, name, description, raw)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return service.ErrNotFound
	}
	return nil
}

// SoftDeleteGroup marks a group deleted and removes its invite token
// atomically.
func (s *GroupsStore) SoftDeleteGroup(ctx context.Context, groupID uuid.UUID, deletedAt time.Time) error {
	return s.tx.WithTx(ctx, func(db DBTX) error {
		tag, err := db.Exec(ctx, `
			UPDATE groups
			SET deleted_at = $2
			WHERE id = $1 AND deleted_at IS NULL
		`, groupID, deletedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return service.ErrNotFound
		}
		_, err = db.Exec(ctx, `DELETE FROM invites WHERE group_id = $1`, groupID)
		return err
	})
}

// ListMembers lists a group's members, owner first.
func (s *GroupsStore) ListMembers(ctx context.Context, groupID uuid.UUID) ([]groups.GroupMember, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.user_id, u.name, u.avatar, m.role, m.joined_at
		FROM memberships m
		JOIN users u ON u.id = m.user_id
		WHERE m.group_id = $1
		ORDER BY
			CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 ELSE 2 END,
			m.joined_at,
			u.name
	`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	members := make([]groups.GroupMember, 0)
	for rows.Next() {
		var (
			member groups.GroupMember
			avatar pgtype.Text
			role   string
		)
		if err := rows.Scan(&member.UserID, &member.Name, &avatar, &role, &member.JoinedAt); err != nil {
			return nil, err
		}
		if avatar.Valid {
			value := avatar.String
			member.Avatar = &value
		}
		member.Role = role
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return members, nil
}

// GetMembership loads a user's live membership in a group.
func (s *GroupsStore) GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	return queryMembership(ctx, s.db, groupID, userID)
}

// UpdateMemberRole sets a non-owner member's role.
func (s *GroupsStore) UpdateMemberRole(ctx context.Context, groupID, userID uuid.UUID, role policy.Role) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE memberships
		SET role = $3
		WHERE group_id = $1 AND user_id = $2 AND role <> 'owner'
	`, groupID, userID, string(role))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return service.ErrNotFound
	}
	return nil
}

// DeleteMembership removes a non-owner member.
func (s *GroupsStore) DeleteMembership(ctx context.Context, groupID, userID uuid.UUID) error {
	tag, err := s.db.Exec(ctx, `
		DELETE FROM memberships
		WHERE group_id = $1 AND user_id = $2 AND role <> 'owner'
	`, groupID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return service.ErrNotFound
	}
	return nil
}

// TransferOwnership demotes the current owner to admin and promotes an existing
// admin to owner in one transaction.
func (s *GroupsStore) TransferOwnership(ctx context.Context, groupID, fromUserID, toUserID uuid.UUID) error {
	return s.tx.WithTx(ctx, func(db DBTX) error {
		var lockedID uuid.UUID
		err := db.QueryRow(ctx, `
			SELECT id FROM groups WHERE id = $1 AND deleted_at IS NULL FOR UPDATE
		`, groupID).Scan(&lockedID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}

		tag, err := db.Exec(ctx, `
			UPDATE memberships
			SET role = 'admin'
			WHERE group_id = $1 AND user_id = $2 AND role = 'owner'
		`, groupID, fromUserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return service.ErrConflict
		}

		tag, err = db.Exec(ctx, `
			UPDATE memberships
			SET role = 'owner'
			WHERE group_id = $1 AND user_id = $2 AND role = 'admin'
		`, groupID, toUserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return service.ErrConflict
		}
		return nil
	})
}

// EnsureInvite returns the group's invite token. It creates the token if the
// group has none (for example after being disabled), and replaces it in place
// when regenerate is true.
func (s *GroupsStore) EnsureInvite(ctx context.Context, groupID, createdBy uuid.UUID, token string, regenerate bool) (string, error) {
	var result string
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var lockedID uuid.UUID
		err := db.QueryRow(ctx, `
			SELECT id FROM groups WHERE id = $1 AND deleted_at IS NULL FOR UPDATE
		`, groupID).Scan(&lockedID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}

		var existingToken string
		err = db.QueryRow(ctx, `
			SELECT token FROM invites WHERE group_id = $1
		`, groupID).Scan(&existingToken)
		switch {
		case err == nil && !regenerate:
			result = existingToken
			return nil
		case err == nil:
			if _, err := db.Exec(ctx, `
				UPDATE invites SET token = $2, created_by = $3 WHERE group_id = $1
			`, groupID, token, createdBy); err != nil {
				return err
			}
		case errors.Is(err, pgx.ErrNoRows):
			if _, err := db.Exec(ctx, `
				INSERT INTO invites (group_id, created_by, token)
				VALUES ($1, $2, $3)
			`, groupID, createdBy, token); err != nil {
				return err
			}
		default:
			return err
		}
		result = token
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			return "", service.ErrConflict
		}
		return "", err
	}
	return result, nil
}

// GetInvite returns the group's invite token, if it has one.
func (s *GroupsStore) GetInvite(ctx context.Context, groupID uuid.UUID) (string, bool, error) {
	var token string
	err := s.db.QueryRow(ctx, `
		SELECT token FROM invites WHERE group_id = $1
	`, groupID).Scan(&token)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	return token, true, nil
}

// DisableInvites removes the group's invite token.
func (s *GroupsStore) DisableInvites(ctx context.Context, groupID uuid.UUID) error {
	_, err := s.db.Exec(ctx, `DELETE FROM invites WHERE group_id = $1`, groupID)
	return err
}

// JoinByInvite redeems an invite token and returns the group with the user's
// membership role. Existing memberships are left unchanged.
func (s *GroupsStore) JoinByInvite(ctx context.Context, token string, userID uuid.UUID) (groups.Group, error) {
	var group groups.Group
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var raw []byte
		err := db.QueryRow(ctx, `
			SELECT g.id, g.name, g.description, g.settings
			FROM invites i
			JOIN groups g ON g.id = i.group_id
			WHERE i.token = $1 AND g.deleted_at IS NULL
			FOR SHARE OF i, g
		`, token).Scan(&group.ID, &group.Name, &group.Description, &raw)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}

		if _, err := db.Exec(ctx, `
			INSERT INTO memberships (user_id, group_id, role)
			VALUES ($1, $2, 'member')
			ON CONFLICT (user_id, group_id) DO NOTHING
		`, userID, group.ID); err != nil {
			return err
		}

		var role string
		if err := db.QueryRow(ctx, `
			SELECT role FROM memberships WHERE user_id = $1 AND group_id = $2
		`, userID, group.ID).Scan(&role); err != nil {
			return err
		}
		group.Role = role

		settings, err := decodeSettings(raw)
		if err != nil {
			return err
		}
		group.Settings = settings
		return nil
	})
	if err != nil {
		return groups.Group{}, err
	}
	return group, nil
}

func decodeSettings(raw []byte) (groups.GroupSettings, error) {
	var settings groups.GroupSettings
	if len(raw) == 0 {
		return settings, nil
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return groups.GroupSettings{}, err
	}
	return settings, nil
}

// queryMembership loads a user's live membership in a group using db, which may
// be the pool or a transaction. It is shared by the group and match stores so
// the live-membership rule has one definition.
func queryMembership(ctx context.Context, db DBTX, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	var (
		membership policy.Membership
		role       string
	)
	err := db.QueryRow(ctx, `
		SELECT m.user_id, m.group_id, m.role
		FROM memberships m
		JOIN groups g ON g.id = m.group_id
		WHERE m.user_id = $1 AND m.group_id = $2 AND g.deleted_at IS NULL
	`, userID, groupID).Scan(&membership.UserID, &membership.GroupID, &role)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return policy.Membership{}, false, nil
		}
		return policy.Membership{}, false, err
	}
	membership.Role = policy.Role(role)
	return membership, true, nil
}
