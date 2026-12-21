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
	m.state, m.best_of, m.score::text, m.share_token, m.created_at,
	m.submitted_at, m.valid_at, m.general_excluded`

// MatchesStore persists matches, participants, and match events.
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
	var (
		membership policy.Membership
		role       string
	)
	err := s.db.QueryRow(ctx, `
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

// CreateMatch inserts the match, its creator on Team A, and the created event
// atomically. For a group match the creator's live membership is verified in
// the same transaction and snapshotted on the participant.
func (s *MatchesStore) CreateMatch(ctx context.Context, match matches.Match, creator matches.Participant, event matches.Event) error {
	var groupID any
	if match.GroupID != nil {
		groupID = *match.GroupID
	}
	data := string(event.Data)
	if data == "" {
		data = "{}"
	}
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		groupMemberAtPlay := false
		if match.GroupID != nil {
			var role string
			err := db.QueryRow(ctx, `
				SELECT m.role
				FROM memberships m
				JOIN groups g ON g.id = m.group_id
				WHERE m.user_id = $1 AND m.group_id = $2 AND g.deleted_at IS NULL
			`, creator.UserID, *match.GroupID).Scan(&role)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return service.ErrForbidden
				}
				return err
			}
			groupMemberAtPlay = true
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO matches (
				id, group_id, created_by, sport, format, state, best_of,
				share_token, created_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		`, match.ID, groupID, match.CreatedBy, match.Sport, match.Format, match.State,
			match.BestOf, match.ShareToken, match.CreatedAt); err != nil {
			return err
		}
		acceptedAt := nullableTime(creator.AcceptedAt)
		if _, err := db.Exec(ctx, `
			INSERT INTO match_participants (
				match_id, user_id, side, accepted_at, group_member_at_play
			)
			VALUES ($1, $2, $3, $4, $5)
		`, match.ID, creator.UserID, creator.Side, acceptedAt, groupMemberAtPlay); err != nil {
			return err
		}
		var actorID any
		if event.ActorID != nil {
			actorID = *event.ActorID
		}
		_, err := db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, $4, $5::jsonb, $6)
		`, event.ID, match.ID, actorID, event.Type, data, event.CreatedAt)
		return err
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

// GetMatchByShareToken loads a match by its current share token.
func (s *MatchesStore) GetMatchByShareToken(ctx context.Context, shareToken string) (matches.Match, error) {
	match, err := scanMatch(s.db.QueryRow(ctx, `
		SELECT `+matchColumns+`
		FROM matches m
		WHERE m.share_token = $1
	`, shareToken))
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

// ListGroupMatches lists a group's matches ordered newest first.
func (s *MatchesStore) ListGroupMatches(ctx context.Context, groupID uuid.UUID, query matches.ListQuery) ([]matches.Match, error) {
	return s.listMatches(ctx, "", groupID, &groupID, query)
}

// ListUserMatches lists every match a user participated in, newest first.
func (s *MatchesStore) ListUserMatches(ctx context.Context, userID uuid.UUID, query matches.ListQuery) ([]matches.Match, error) {
	return s.listMatches(ctx, " JOIN match_participants mp ON mp.match_id = m.id AND mp.user_id = $1", userID, nil, query)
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

// RotateShareToken replaces a match's share token in place under a row lock
// and returns the token it replaced so the caller can invalidate exactly that
// token even under concurrent rotations.
func (s *MatchesStore) RotateShareToken(ctx context.Context, matchID uuid.UUID, token string) (string, error) {
	var oldToken string
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		err := db.QueryRow(ctx, `
			SELECT share_token FROM matches WHERE id = $1 FOR UPDATE
		`, matchID).Scan(&oldToken)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return service.ErrNotFound
			}
			return err
		}
		if _, err := db.Exec(ctx, `
			UPDATE matches SET share_token = $2 WHERE id = $1
		`, matchID, token); err != nil {
			if isUniqueViolation(err) {
				return service.ErrConflict
			}
			return err
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return oldToken, nil
}

// JoinMatch claims an open slot atomically. An existing participant is a no-op;
// a full side or non-open match is a conflict. For a group match, current live
// membership is rechecked inside the transaction and snapshotted on the
// participant.
func (s *MatchesStore) JoinMatch(ctx context.Context, input matches.JoinInput) error {
	return s.tx.WithTx(ctx, func(db DBTX) error {
		var state, format string
		var groupID pgtype.UUID
		err := db.QueryRow(ctx, `
			SELECT state, format, group_id FROM matches WHERE id = $1 FOR UPDATE
		`, input.MatchID).Scan(&state, &format, &groupID)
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
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if state != matches.StateOpen {
			return service.ErrConflict
		}
		groupMemberAtPlay := false
		if groupID.Valid {
			groupUUID := uuid.UUID(groupID.Bytes)
			var role string
			err := db.QueryRow(ctx, `
				SELECT m.role
				FROM memberships m
				JOIN groups g ON g.id = m.group_id
				WHERE m.user_id = $1 AND m.group_id = $2 AND g.deleted_at IS NULL
			`, input.UserID, groupUUID).Scan(&role)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return service.ErrForbidden
				}
				return err
			}
			groupMemberAtPlay = true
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
			VALUES ($1, $2, $3, $4, $5)
		`, input.MatchID, input.UserID, input.Side, input.AcceptedAt, groupMemberAtPlay); err != nil {
			return err
		}
		eventData, err := json.Marshal(map[string]string{"side": input.Side})
		if err != nil {
			return err
		}
		_, err = db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'joined', $4::jsonb, $5)
		`, input.EventID, input.MatchID, input.UserID, string(eventData), input.AcceptedAt)
		return err
	})
}

// MarkResultPending moves an open match to pending with the submitted score and
// records the submitted event atomically.
func (s *MatchesStore) MarkResultPending(ctx context.Context, input matches.ResultTransition) error {
	scoreJSON, err := json.Marshal(input.Score)
	if err != nil {
		return err
	}
	return s.tx.WithTx(ctx, func(db DBTX) error {
		tag, err := db.Exec(ctx, `
			UPDATE matches
			SET state = 'pending', score = $2::jsonb, submitted_by = $3, submitted_at = $4
			WHERE id = $1 AND state = 'open'
		`, input.MatchID, string(scoreJSON), input.UserID, input.SubmittedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return service.ErrConflict
		}
		_, err = db.Exec(ctx, `
			INSERT INTO match_events (id, match_id, actor_id, type, data, created_at)
			VALUES ($1, $2, $3, 'submitted', '{}'::jsonb, $4)
		`, input.EventID, input.MatchID, input.UserID, input.SubmittedAt)
		return err
	})
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMatch(row rowScanner) (matches.Match, error) {
	var (
		match       matches.Match
		groupID     pgtype.UUID
		submittedBy pgtype.UUID
		scoreText   pgtype.Text
		createdAt   time.Time
		submittedAt pgtype.Timestamptz
		validAt     pgtype.Timestamptz
	)
	err := row.Scan(
		&match.ID, &groupID, &match.CreatedBy, &submittedBy, &match.Sport, &match.Format,
		&match.State, &match.BestOf, &scoreText, &match.ShareToken, &createdAt,
		&submittedAt, &validAt, &match.GeneralExcluded,
	)
	if err != nil {
		return matches.Match{}, err
	}
	match.GroupID = uuidPtr(groupID)
	match.SubmittedBy = uuidPtr(submittedBy)
	match.CreatedAt = createdAt.UTC()
	match.SubmittedAt = timePtr(submittedAt)
	match.ValidAt = timePtr(validAt)
	if scoreText.Valid {
		var score matches.Score
		if err := json.Unmarshal([]byte(scoreText.String), &score); err != nil {
			return matches.Match{}, err
		}
		match.Score = &score
	}
	return match, nil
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
