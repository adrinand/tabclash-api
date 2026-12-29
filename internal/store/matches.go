package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

const matchColumns = `
	m.id, m.group_id, m.created_by, m.submitted_by, m.sport, m.format,
	m.state, m.best_of, m.score::text, m.revision, m.created_at,
	m.submitted_at, m.valid_at, m.friendly, m.confirmed_by, m.confirmed_at,
	EXISTS (
		SELECT 1 FROM match_disputes d
		WHERE d.match_id = m.id AND d.status = 'open'
	) AS has_open_dispute`

// MatchesStore persists matches, participants, match events, disputes, and
// transactional job enqueues.
type MatchesStore struct {
	db DBTX
	tx *TxRunner
}

// NewMatchesStore constructs a MatchesStore over pool.
func NewMatchesStore(pool *pgxpool.Pool) *MatchesStore {
	return &MatchesStore{db: pool, tx: NewTxRunner(pool)}
}

// GetGroupContext loads a live group's name and settings for match operations.
func (s *MatchesStore) GetGroupContext(ctx context.Context, groupID uuid.UUID) (matches.GroupContext, error) {
	var (
		group matches.GroupContext
		raw   []byte
	)
	err := s.db.QueryRow(ctx, `
		SELECT id, name, settings
		FROM groups
		WHERE id = $1 AND deleted_at IS NULL
	`, groupID).Scan(&group.ID, &group.Name, &raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return matches.GroupContext{}, service.ErrNotFound
		}
		return matches.GroupContext{}, err
	}
	settings, err := decodeSettings(raw)
	if err != nil {
		return matches.GroupContext{}, err
	}
	group.Settings = settings
	return group, nil
}

// GetMembership loads a user's live membership in a group.
func (s *MatchesStore) GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	return queryMembership(ctx, s.db, groupID, userID)
}

// ListGroupManagers returns the current owner/admin memberships for a live
// group, used for conflict-of-interest authorization on match resolution and
// edits.
func (s *MatchesStore) ListGroupManagers(ctx context.Context, groupID uuid.UUID) ([]policy.Manager, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.user_id, m.role
		FROM memberships m
		JOIN groups g ON g.id = m.group_id
		JOIN users u ON u.id = m.user_id
		WHERE m.group_id = $1 AND g.deleted_at IS NULL AND u.deleted_at IS NULL
			AND m.role IN ('owner', 'admin')
		ORDER BY CASE m.role WHEN 'owner' THEN 0 ELSE 1 END, m.joined_at, m.user_id
	`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	managers := make([]policy.Manager, 0)
	for rows.Next() {
		var (
			manager policy.Manager
			role    string
		)
		if err := rows.Scan(&manager.UserID, &role); err != nil {
			return nil, err
		}
		manager.Role = policy.Role(role)
		managers = append(managers, manager)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return managers, nil
}

// CreateMatch inserts the match, creator, event, seed, and reminder/expiry jobs
// atomically.
func (s *MatchesStore) CreateMatch(ctx context.Context, match matches.Match, creator matches.Participant, event matches.Event) error {
	data := string(event.Data)
	if data == "" {
		data = "{}"
	}
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		_, ok, err := queryMembership(ctx, db, match.GroupID, creator.UserID)
		if err != nil {
			return err
		}
		if !ok {
			return service.ErrForbidden
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO matches (
				id, group_id, created_by, sport, format, state, best_of,
				friendly, created_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		`, match.ID, match.GroupID, match.CreatedBy, match.Sport, match.Format, match.State,
			match.BestOf, match.Friendly, match.CreatedAt); err != nil {
			return err
		}
		acceptedAt := nullableTime(creator.AcceptedAt)
		if _, err := db.Exec(ctx, `
			INSERT INTO match_participants (
				match_id, user_id, side, accepted_at, group_member_at_play
			)
			VALUES ($1, $2, $3, $4, true)
		`, match.ID, creator.UserID, creator.Side, acceptedAt); err != nil {
			return err
		}
		var actorID any
		if event.ActorID != nil {
			actorID = *event.ActorID
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6)
		`, event.ID, match.ID, actorID, event.Type, data, event.CreatedAt); err != nil {
			return err
		}
		if !match.Friendly {
			if err := captureRatingSeed(ctx, db, creator.UserID, match.GroupID, match.Sport, match.Format); err != nil {
				return err
			}
		}
		payload := map[string]any{"match_id": match.ID}
		if !match.ReminderAt.IsZero() {
			if err := enqueueJob(ctx, db, "match_reminder", "match_reminder:"+match.ID.String(), payload, match.ReminderAt); err != nil {
				return err
			}
		}
		if !match.ExpiryAt.IsZero() {
			if err := enqueueJob(ctx, db, "match_expiry", "match_expiry:"+match.ID.String(), payload, match.ExpiryAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && isUniqueViolation(err) {
		return service.ErrConflict
	}
	return err
}

// GetMatch loads a match by id.
func (s *MatchesStore) GetMatch(ctx context.Context, matchID uuid.UUID) (matches.Match, error) {
	match, err := scanMatch(s.db.QueryRow(ctx, `
		SELECT `+matchColumns+`
		FROM matches m
		WHERE m.id = $1
	`, matchID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return matches.Match{}, service.ErrNotFound
		}
		return matches.Match{}, err
	}
	return match, nil
}

// ListParticipants returns participants (with user name and avatar) grouped by
// match id.
func (s *MatchesStore) ListParticipants(ctx context.Context, matchIDs []uuid.UUID) (map[uuid.UUID][]matches.Participant, error) {
	result := make(map[uuid.UUID][]matches.Participant, len(matchIDs))
	if len(matchIDs) == 0 {
		return result, nil
	}
	ids := make([]string, len(matchIDs))
	for index, id := range matchIDs {
		ids[index] = id.String()
	}
	rows, err := s.db.Query(ctx, `
		SELECT mp.match_id, mp.user_id, u.name, u.avatar, mp.side,
			mp.accepted_at, mp.group_member_at_play
		FROM match_participants mp
		JOIN users u ON u.id = mp.user_id
		WHERE mp.match_id = ANY($1::uuid[])
		ORDER BY mp.match_id, mp.accepted_at NULLS LAST, mp.user_id
	`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			matchID     uuid.UUID
			avatar      pgtype.Text
			accepted    pgtype.Timestamptz
			participant matches.Participant
		)
		if err := rows.Scan(&matchID, &participant.UserID, &participant.Name, &avatar,
			&participant.Side, &accepted, &participant.GroupMemberAtPlay); err != nil {
			return nil, err
		}
		if avatar.Valid {
			value := avatar.String
			participant.Avatar = &value
		}
		participant.AcceptedAt = timePtr(accepted)
		result[matchID] = append(result[matchID], participant)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ListEvents returns a match's event timeline in ascending order.
func (s *MatchesStore) ListEvents(ctx context.Context, matchID uuid.UUID) ([]matches.Event, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, type, actor_id, data::text, created_at
		FROM match_events
		WHERE match_id = $1
		ORDER BY created_at, id
	`, matchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]matches.Event, 0)
	for rows.Next() {
		var (
			event     matches.Event
			actorID   pgtype.UUID
			data      string
			createdAt time.Time
		)
		if err := rows.Scan(&event.ID, &event.Type, &actorID, &data, &createdAt); err != nil {
			return nil, err
		}
		event.ActorID = uuidPtr(actorID)
		if data == "" {
			data = "{}"
		}
		event.Data = json.RawMessage(data)
		event.CreatedAt = createdAt.UTC()
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// ListDisputes returns a match's dispute flags newest first.
func (s *MatchesStore) ListDisputes(ctx context.Context, matchID uuid.UUID) ([]matches.Dispute, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, match_id, opened_by, reason, status, resolution,
			resolved_by, resolved_at, created_at
		FROM match_disputes
		WHERE match_id = $1
		ORDER BY created_at DESC, id DESC
	`, matchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	disputes := make([]matches.Dispute, 0)
	for rows.Next() {
		dispute, err := scanDispute(rows)
		if err != nil {
			return nil, err
		}
		disputes = append(disputes, dispute)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return disputes, nil
}

// ListGroupMatches lists a group's matches ordered newest first.
func (s *MatchesStore) ListGroupMatches(ctx context.Context, groupID uuid.UUID, query matches.ListQuery) ([]matches.Match, error) {
	return s.listMatches(ctx, "", groupID, &groupID, query)
}

// ListUserMatches lists matches the user participated in within groups they
// currently belong to, newest first.
func (s *MatchesStore) ListUserMatches(ctx context.Context, userID uuid.UUID, query matches.ListQuery) ([]matches.Match, error) {
	return s.listMatches(ctx, `
		JOIN match_participants mp ON mp.match_id = m.id AND mp.user_id = $1
		JOIN memberships cm ON cm.group_id = m.group_id AND cm.user_id = $1
		JOIN groups g ON g.id = m.group_id AND g.deleted_at IS NULL
	`, userID, nil, query)
}

func (s *MatchesStore) listMatches(ctx context.Context, join string, firstArg uuid.UUID, groupID *uuid.UUID, query matches.ListQuery) ([]matches.Match, error) {
	args := []any{firstArg}
	conditions := make([]string, 0, 6)
	if groupID != nil {
		conditions = append(conditions, "m.group_id = $1")
	}
	addArg := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	if query.Sport != "" {
		conditions = append(conditions, "m.sport = "+addArg(query.Sport))
	}
	if query.Format != "" {
		conditions = append(conditions, "m.format = "+addArg(query.Format))
	}
	if query.State != "" {
		conditions = append(conditions, "m.state = "+addArg(query.State))
	}
	if query.Player != nil {
		conditions = append(conditions, "EXISTS (SELECT 1 FROM match_participants fp WHERE fp.match_id = m.id AND fp.user_id = "+addArg(*query.Player)+")")
	}
	if query.CursorTime != nil && query.CursorID != nil {
		timePlaceholder := addArg(*query.CursorTime)
		idPlaceholder := addArg(*query.CursorID)
		conditions = append(conditions, fmt.Sprintf("(m.created_at, m.id) < (%s, %s)", timePlaceholder, idPlaceholder))
	}
	sql := "SELECT " + matchColumns + " FROM matches m" + join
	if len(conditions) > 0 {
		sql += " WHERE " + strings.Join(conditions, " AND ")
	}
	sql += " ORDER BY m.created_at DESC, m.id DESC LIMIT " + addArg(query.Limit)

	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]matches.Match, 0)
	for rows.Next() {
		match, err := scanMatch(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, match)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// JoinMatch atomically claims an open slot, rechecking live membership and
// capturing the rating seed for a rated match.
func (s *MatchesStore) JoinMatch(ctx context.Context, input matches.JoinInput) (matches.MutationResult, error) {
	var result matches.MutationResult
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var state, format, sport string
		var friendly bool
		var groupID uuid.UUID
		var revision int64
		err := db.QueryRow(ctx, `
			SELECT state, format, sport, friendly, group_id, revision
			FROM matches WHERE id = $1 FOR UPDATE
		`, input.MatchID).Scan(&state, &format, &sport, &friendly, &groupID, &revision)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}

		var existingSide string
		err = db.QueryRow(ctx, `
			SELECT side FROM match_participants WHERE match_id = $1 AND user_id = $2
		`, input.MatchID, input.UserID).Scan(&existingSide)
		if err == nil {
			_, ok, err := queryMembership(ctx, db, groupID, input.UserID)
			if err != nil {
				return err
			}
			if !ok {
				return service.ErrNotFound
			}
			result = matches.MutationResult{Changed: false, Revision: revision, State: state}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if state != matches.StateOpen {
			return service.ErrConflict
		}
		_, ok, err := queryMembership(ctx, db, groupID, input.UserID)
		if err != nil {
			return err
		}
		if !ok {
			return service.ErrNotFound
		}
		capacity := 1
		if format == matches.FormatDoubles {
			capacity = 2
		}
		var count int
		if err := db.QueryRow(ctx, `
			SELECT count(*) FROM match_participants WHERE match_id = $1 AND side = $2
		`, input.MatchID, input.Side).Scan(&count); err != nil {
			return err
		}
		if count >= capacity {
			return service.ErrConflict
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_participants (
				match_id, user_id, side, accepted_at, group_member_at_play
			)
			VALUES ($1, $2, $3, $4, true)
		`, input.MatchID, input.UserID, input.Side, input.AcceptedAt); err != nil {
			return err
		}
		eventData, err := json.Marshal(map[string]string{"side": input.Side})
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'joined', $4::jsonb, $5)
		`, input.EventID, input.MatchID, input.UserID, string(eventData), input.AcceptedAt); err != nil {
			return err
		}
		if err := db.QueryRow(ctx, `
			UPDATE matches SET revision = revision + 1 WHERE id = $1 RETURNING revision
		`, input.MatchID).Scan(&revision); err != nil {
			return err
		}
		if !friendly {
			if err := captureRatingSeed(ctx, db, input.UserID, groupID, sport, format); err != nil {
				return err
			}
		}
		result = matches.MutationResult{Changed: true, Revision: revision, State: state}
		return nil
	})
	if err != nil {
		return matches.MutationResult{}, err
	}
	return result, nil
}

// MarkResultPending moves an open match to pending with the submitted score,
// records the submitted event, and enqueues 24-hour auto-validation.
func (s *MatchesStore) MarkResultPending(ctx context.Context, input matches.ResultTransition) (matches.MutationResult, error) {
	scoreJSON, err := json.Marshal(input.Score)
	if err != nil {
		return matches.MutationResult{}, err
	}
	autoValidateAt := input.AutoValidateAt
	if autoValidateAt.IsZero() {
		autoValidateAt = input.SubmittedAt.Add(matches.DefaultAutoValidateAfter)
	}
	var result matches.MutationResult
	err = s.tx.WithTx(ctx, func(db DBTX) error {
		var revision int64
		err := db.QueryRow(ctx, `
			UPDATE matches
			SET state = 'pending', score = $2::jsonb, submitted_by = $3,
				submitted_at = $4, revision = revision + 1
			WHERE id = $1 AND state = 'open'
			RETURNING revision
		`, input.MatchID, string(scoreJSON), input.UserID, input.SubmittedAt).Scan(&revision)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrConflict
			}
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'submitted', '{}'::jsonb, $4)
		`, input.EventID, input.MatchID, input.UserID, input.SubmittedAt); err != nil {
			return err
		}
		if err := insertMatchNotifications(ctx, db, input.MatchID, matches.NotificationResultSubmitted,
			input.NotificationRecipients, input.SubmittedAt); err != nil {
			return err
		}
		payload := map[string]any{"match_id": input.MatchID}
		if err := enqueueJob(ctx, db, "result_auto_validate",
			"result_auto_validate:"+input.MatchID.String(), payload, autoValidateAt); err != nil {
			return err
		}
		result = matches.MutationResult{Changed: true, Revision: revision, State: matches.StatePending}
		return nil
	})
	if err != nil {
		return matches.MutationResult{}, err
	}
	return result, nil
}

// ConfirmResult moves a pending match to valid and enqueues rating-apply and
// engagement jobs atomically.
func (s *MatchesStore) ConfirmResult(ctx context.Context, input matches.ConfirmTransition) (matches.MutationResult, error) {
	var result matches.MutationResult
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var state string
		var friendly bool
		err := db.QueryRow(ctx, `
			SELECT state, friendly
			FROM matches WHERE id = $1 FOR UPDATE
		`, input.MatchID).Scan(&state, &friendly)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}
		if state != matches.StatePending {
			return service.ErrConflict
		}
		var revision int64
		if err := db.QueryRow(ctx, `
			UPDATE matches
			SET state = 'valid', valid_at = $2, confirmed_by = $3,
				confirmed_at = $2, revision = revision + 1
			WHERE id = $1 AND state = 'pending'
			RETURNING revision
		`, input.MatchID, input.ConfirmedAt, input.UserID).Scan(&revision); err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'confirmed', '{}'::jsonb, $4)
		`, input.EventID, input.MatchID, input.UserID, input.ConfirmedAt); err != nil {
			return err
		}
		if err := insertMatchNotifications(ctx, db, input.MatchID, matches.NotificationResultConfirmed,
			input.NotificationRecipients, input.ConfirmedAt); err != nil {
			return err
		}
		if !friendly {
			if err := enqueueJob(ctx, db, "rating_apply",
				"rating_apply:"+input.MatchID.String(),
				map[string]any{"match_id": input.MatchID}, input.ConfirmedAt); err != nil {
				return err
			}
		}
		if err := enqueueJob(ctx, db, "engagement_match_valid",
			"engagement_match_valid:"+input.MatchID.String(),
			map[string]any{"match_id": input.MatchID}, input.ConfirmedAt); err != nil {
			return err
		}
		if err := enqueueJob(ctx, db, "engagement_confirmation",
			"engagement_confirmation:"+input.MatchID.String()+":"+input.UserID.String(),
			map[string]any{"match_id": input.MatchID, "user_id": input.UserID}, input.ConfirmedAt); err != nil {
			return err
		}
		result = matches.MutationResult{Changed: true, Revision: revision, State: matches.StateValid}
		return nil
	})
	if err != nil {
		return matches.MutationResult{}, err
	}
	return result, nil
}

// CreateDispute moves a pending match into the disputed state and inserts its
// open dispute record and disputed event in the same transaction.
func (s *MatchesStore) CreateDispute(ctx context.Context, input matches.DisputeTransition) (matches.Dispute, matches.MutationResult, error) {
	var result matches.Dispute
	var mutation matches.MutationResult
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var state string
		var revision int64
		err := db.QueryRow(ctx, `SELECT state, revision FROM matches WHERE id = $1 FOR UPDATE`, input.MatchID).Scan(&state, &revision)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}
		existing, err := scanDispute(db.QueryRow(ctx, `
			SELECT id, match_id, opened_by, reason, status, resolution,
				resolved_by, resolved_at, created_at
			FROM match_disputes
			WHERE match_id = $1 AND status = 'open'
		`, input.MatchID))
		if err == nil {
			if existing.OpenedBy == input.UserID {
				result = existing
				mutation = matches.MutationResult{Changed: false, Revision: revision, State: matches.StateDisputed}
				return nil
			}
			return service.ErrConflict
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if state != matches.StatePending {
			return service.ErrConflict
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_disputes (id, match_id, opened_by, reason, status, created_at)
			VALUES ($1, $2, $3, $4, 'open', $5)
		`, input.DisputeID, input.MatchID, input.UserID, input.Reason, input.CreatedAt); err != nil {
			if isUniqueViolation(err) {
				return service.ErrConflict
			}
			return err
		}
		if err := db.QueryRow(ctx, `
			UPDATE matches SET state = 'disputed', revision = revision + 1
			WHERE id = $1 AND state = 'pending'
			RETURNING revision
		`, input.MatchID).Scan(&revision); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrConflict
			}
			return err
		}
		eventData, err := json.Marshal(map[string]any{"dispute_id": input.DisputeID, "reason": input.Reason})
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'disputed', $4::jsonb, $5)
		`, input.EventID, input.MatchID, input.UserID, string(eventData), input.CreatedAt); err != nil {
			return err
		}
		if err := insertMatchNotifications(ctx, db, input.MatchID, matches.NotificationMatchDisputed,
			input.NotificationRecipients, input.CreatedAt); err != nil {
			return err
		}
		result = matches.Dispute{
			ID:        input.DisputeID,
			MatchID:   input.MatchID,
			OpenedBy:  input.UserID,
			Reason:    input.Reason,
			Status:    matches.DisputeStatusOpen,
			CreatedAt: input.CreatedAt,
		}
		mutation = matches.MutationResult{Changed: true, Revision: revision, State: matches.StateDisputed}
		return nil
	})
	if err != nil {
		return matches.Dispute{}, matches.MutationResult{}, err
	}
	return result, mutation, nil
}

// ResolveMatch agrees or voids a disputed match, closes its dispute, audits it,
// and enqueues jobs when the result becomes valid.
func (s *MatchesStore) ResolveMatch(ctx context.Context, input matches.ResolveTransition) (matches.MutationResult, error) {
	var result matches.MutationResult
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var state string
		var friendly bool
		err := db.QueryRow(ctx, `
			SELECT state, friendly FROM matches WHERE id = $1 FOR UPDATE
		`, input.MatchID).Scan(&state, &friendly)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}
		if state != matches.StateDisputed {
			return service.ErrConflict
		}
		targetState := matches.StateVoided
		if input.Resolution == matches.DisputeResolutionValid {
			targetState = matches.StateValid
		}
		var revision int64
		if targetState == matches.StateVoided {
			err = db.QueryRow(ctx, `
				UPDATE matches SET state = 'voided', revision = revision + 1
				WHERE id = $1
				RETURNING revision
			`, input.MatchID).Scan(&revision)
		} else {
			err = db.QueryRow(ctx, `
				UPDATE matches
				SET state = 'valid', valid_at = COALESCE(valid_at, $2), revision = revision + 1
				WHERE id = $1
				RETURNING revision
			`, input.MatchID, input.Now).Scan(&revision)
		}
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			UPDATE match_disputes
			SET status = 'resolved', resolution = $2, resolved_by = $3, resolved_at = $4
			WHERE match_id = $1 AND status = 'open'
		`, input.MatchID, input.Resolution, input.ActorID, input.Now); err != nil {
			return err
		}
		eventData, err := json.Marshal(map[string]any{"resolution": input.Resolution})
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'resolved', $4::jsonb, $5)
		`, input.EventID, input.MatchID, input.ActorID, string(eventData), input.Now); err != nil {
			return err
		}
		auditType := "match_resolved"
		if targetState == matches.StateVoided {
			auditType = "match_voided"
		}
		auditData, err := json.Marshal(map[string]any{
			"match_id":   input.MatchID,
			"resolution": input.Resolution,
		})
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO audit_events (id, user_id, type, data, created_at)
			VALUES ($1, $2, $3, $4::jsonb, $5)
		`, input.AuditID, input.ActorID, auditType, string(auditData), input.Now); err != nil {
			return err
		}
		notificationType := matches.NotificationResultVoided
		if targetState == matches.StateValid {
			notificationType = matches.NotificationResultConfirmed
		}
		if err := insertMatchNotifications(ctx, db, input.MatchID, notificationType,
			input.NotificationRecipients, input.Now); err != nil {
			return err
		}
		if targetState == matches.StateValid {
			if !friendly {
				if err := enqueueJob(ctx, db, "rating_apply",
					"rating_apply:"+input.MatchID.String(),
					map[string]any{"match_id": input.MatchID}, input.Now); err != nil {
					return err
				}
			}
			if err := enqueueJob(ctx, db, "engagement_match_valid",
				"engagement_match_valid:"+input.MatchID.String(),
				map[string]any{"match_id": input.MatchID}, input.Now); err != nil {
				return err
			}
		}
		result = matches.MutationResult{Changed: true, Revision: revision, State: targetState}
		return nil
	})
	if err != nil {
		return matches.MutationResult{}, err
	}
	return result, nil
}

// EditMatch edits or finalizes a pending/disputed match; agreed matches are
// immutable and finalizing triggers resolution jobs.
func (s *MatchesStore) EditMatch(ctx context.Context, input matches.EditTransition) (matches.MutationResult, error) {
	var result matches.MutationResult
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		var (
			state       string
			friendly    bool
			scoreText   pgtype.Text
			submittedAt pgtype.Timestamptz
			validAt     pgtype.Timestamptz
		)
		err := db.QueryRow(ctx, `
			SELECT state, friendly, score::text, submitted_at, valid_at
			FROM matches WHERE id = $1 FOR UPDATE
		`, input.MatchID).Scan(&state, &friendly, &scoreText, &submittedAt, &validAt)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}
		if state != matches.StatePending && state != matches.StateDisputed {
			return service.ErrConflict
		}
		newState := state
		if input.State != nil {
			newState = *input.State
		}
		if newState == matches.StatePending && state != matches.StatePending {
			return service.ErrConflict
		}
		if newState != matches.StatePending && newState != matches.StateDisputed &&
			newState != matches.StateValid && newState != matches.StateVoided {
			return service.ErrConflict
		}
		if newState != matches.StateVoided && input.Score == nil && !scoreText.Valid {
			return service.ErrConflict
		}
		effectiveScore := ""
		if input.Score != nil {
			raw, err := json.Marshal(input.Score)
			if err != nil {
				return err
			}
			effectiveScore = string(raw)
		} else if scoreText.Valid {
			effectiveScore = scoreText.String
		}
		newValidAt := validAt
		if newState == matches.StateValid && !newValidAt.Valid {
			newValidAt = pgtype.Timestamptz{Time: input.Now, Valid: true}
		}
		var scoreArg any
		if effectiveScore != "" {
			scoreArg = effectiveScore
		}
		var revision int64
		if err := db.QueryRow(ctx, `
			UPDATE matches
			SET score = $2::jsonb, state = $3, valid_at = $4,
				submitted_at = COALESCE(submitted_at, $5), revision = revision + 1
			WHERE id = $1
			RETURNING revision
		`, input.MatchID, scoreArg, newState, newValidAt, input.Now).Scan(&revision); err != nil {
			return err
		}
		if newState == matches.StateValid || newState == matches.StateVoided {
			if _, err := db.Exec(ctx, `
				UPDATE match_disputes
				SET status = 'resolved', resolution = $2, resolved_by = $3, resolved_at = $4
				WHERE match_id = $1 AND status = 'open'
			`, input.MatchID, newState, input.ActorID, input.Now); err != nil {
				return err
			}
		}
		scoreJSON := json.RawMessage("null")
		if effectiveScore != "" {
			scoreJSON = json.RawMessage(effectiveScore)
		}
		eventData, err := json.Marshal(map[string]any{
			"state": newState,
			"score": scoreJSON,
		})
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'edited', $4::jsonb, $5)
		`, input.EventID, input.MatchID, input.ActorID, string(eventData), input.Now); err != nil {
			return err
		}
		auditData, err := json.Marshal(map[string]any{
			"match_id": input.MatchID,
			"state":    newState,
		})
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO audit_events (id, user_id, type, data, created_at)
			VALUES ($1, $2, 'match_edited', $3::jsonb, $4)
		`, input.AuditID, input.ActorID, string(auditData), input.Now); err != nil {
			return err
		}
		if newState == matches.StateValid || newState == matches.StateVoided {
			notificationType := matches.NotificationResultVoided
			if newState == matches.StateValid {
				notificationType = matches.NotificationResultConfirmed
			}
			if err := insertMatchNotifications(ctx, db, input.MatchID, notificationType,
				input.NotificationRecipients, input.Now); err != nil {
				return err
			}
		}
		if newState == matches.StateValid {
			if !friendly {
				if err := enqueueJob(ctx, db, "rating_apply",
					"rating_apply:"+input.MatchID.String(),
					map[string]any{"match_id": input.MatchID}, input.Now); err != nil {
					return err
				}
			}
			if err := enqueueJob(ctx, db, "engagement_match_valid",
				"engagement_match_valid:"+input.MatchID.String(),
				map[string]any{"match_id": input.MatchID}, input.Now); err != nil {
				return err
			}
		}
		result = matches.MutationResult{Changed: true, Revision: revision, State: newState}
		return nil
	})
	if err != nil {
		return matches.MutationResult{}, err
	}
	return result, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMatch(row rowScanner) (matches.Match, error) {
	var (
		match       matches.Match
		submittedBy pgtype.UUID
		scoreText   pgtype.Text
		createdAt   time.Time
		submittedAt pgtype.Timestamptz
		validAt     pgtype.Timestamptz
		confirmedBy pgtype.UUID
		confirmedAt pgtype.Timestamptz
	)
	err := row.Scan(
		&match.ID, &match.GroupID, &match.CreatedBy, &submittedBy, &match.Sport, &match.Format,
		&match.State, &match.BestOf, &scoreText, &match.Revision, &createdAt,
		&submittedAt, &validAt, &match.Friendly, &confirmedBy, &confirmedAt, &match.HasOpenDispute,
	)
	if err != nil {
		return matches.Match{}, err
	}
	match.SubmittedBy = uuidPtr(submittedBy)
	match.CreatedAt = createdAt.UTC()
	match.SubmittedAt = timePtr(submittedAt)
	match.ValidAt = timePtr(validAt)
	match.ConfirmedBy = uuidPtr(confirmedBy)
	match.ConfirmedAt = timePtr(confirmedAt)
	if scoreText.Valid {
		var score matches.Score
		if err := json.Unmarshal([]byte(scoreText.String), &score); err != nil {
			return matches.Match{}, err
		}
		match.Score = &score
	}
	return match, nil
}

func scanDispute(row rowScanner) (matches.Dispute, error) {
	var (
		dispute    matches.Dispute
		resolution pgtype.Text
		resolvedBy pgtype.UUID
		resolvedAt pgtype.Timestamptz
	)
	err := row.Scan(
		&dispute.ID, &dispute.MatchID, &dispute.OpenedBy, &dispute.Reason,
		&dispute.Status, &resolution, &resolvedBy, &resolvedAt, &dispute.CreatedAt,
	)
	if err != nil {
		return matches.Dispute{}, err
	}
	if resolution.Valid {
		value := resolution.String
		dispute.Resolution = &value
	}
	dispute.ResolvedBy = uuidPtr(resolvedBy)
	dispute.ResolvedAt = timePtr(resolvedAt)
	dispute.CreatedAt = dispute.CreatedAt.UTC()
	return dispute, nil
}

func uuidPtr(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	value := uuid.UUID(id.Bytes)
	return &value
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}

func timePtr(value pgtype.Timestamptz) *time.Time {
	if !value.Valid {
		return nil
	}
	result := value.Time.UTC()
	return &result
}
