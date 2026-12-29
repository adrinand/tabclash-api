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
	"github.com/adrinand/tabclash-api/internal/service/engagement"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

// EngagementStore persists XP, achievements, notifications, and engagement
// read queries.
type EngagementStore struct {
	db DBTX
	tx *TxRunner
}

// NewEngagementStore constructs an EngagementStore over pool.
func NewEngagementStore(pool *pgxpool.Pool) *EngagementStore {
	return &EngagementStore{db: pool, tx: NewTxRunner(pool)}
}

// GetMembership loads a user's live group membership.
func (s *EngagementStore) GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	return queryMembership(ctx, s.db, groupID, userID)
}

// GetUserTimezone returns the user's IANA timezone, falling back to UTC.
func (s *EngagementStore) GetUserTimezone(ctx context.Context, userID uuid.UUID) (string, error) {
	var timezone string
	err := s.db.QueryRow(ctx, `
		SELECT timezone FROM users WHERE id = $1 AND deleted_at IS NULL
	`, userID).Scan(&timezone)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", service.ErrNotFound
		}
		return "", err
	}
	if timezone == "" {
		timezone = "UTC"
	}
	return timezone, nil
}

// GetProfileCard returns the public identity fields of an active user.
func (s *EngagementStore) GetProfileCard(ctx context.Context, userID uuid.UUID) (engagement.Profile, error) {
	var (
		profile engagement.Profile
		avatar  pgtype.Text
	)
	err := s.db.QueryRow(ctx, `
		SELECT id, name, avatar FROM users WHERE id = $1 AND deleted_at IS NULL
	`, userID).Scan(&profile.UserID, &profile.Name, &avatar)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return engagement.Profile{}, service.ErrNotFound
		}
		return engagement.Profile{}, err
	}
	if avatar.Valid {
		value := avatar.String
		profile.Avatar = &value
	}
	return profile, nil
}

// CanViewProfile reports whether viewer shares a group or a match with target.
func (s *EngagementStore) CanViewProfile(ctx context.Context, viewerID, targetID uuid.UUID) (bool, error) {
	if viewerID == targetID {
		return true, nil
	}
	var allowed bool
	err := s.db.QueryRow(ctx, `
		SELECT
			EXISTS (
				SELECT 1
				FROM memberships a
				JOIN memberships b ON b.group_id = a.group_id
				JOIN groups g ON g.id = a.group_id AND g.deleted_at IS NULL
				WHERE a.user_id = $1 AND b.user_id = $2
			)
			OR EXISTS (
				SELECT 1
				FROM match_participants a
				JOIN match_participants b ON b.match_id = a.match_id
				WHERE a.user_id = $1 AND b.user_id = $2
			)
	`, viewerID, targetID).Scan(&allowed)
	return allowed, err
}

// ListAchievements loads the active seeded catalog in display order.
func (s *EngagementStore) ListAchievements(ctx context.Context) ([]engagement.CatalogEntry, error) {
	rows, err := s.db.Query(ctx, `
		SELECT code, name, description, icon, criteria_type, threshold, sort_order
		FROM achievements
		WHERE active
		ORDER BY sort_order, code
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]engagement.CatalogEntry, 0)
	for rows.Next() {
		var entry engagement.CatalogEntry
		if err := rows.Scan(&entry.Code, &entry.Name, &entry.Description, &entry.Icon,
			&entry.CriteriaType, &entry.Threshold, &entry.SortOrder); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

// ListUserAchievements returns a player's unlocked achievement timestamps.
func (s *EngagementStore) ListUserAchievements(ctx context.Context, userID uuid.UUID) (map[string]time.Time, error) {
	rows, err := s.db.Query(ctx, `
		SELECT achievement_code, unlocked_at
		FROM user_achievements
		WHERE user_id = $1
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	unlocked := make(map[string]time.Time)
	for rows.Next() {
		var code string
		var at time.Time
		if err := rows.Scan(&code, &at); err != nil {
			return nil, err
		}
		unlocked[code] = at.UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return unlocked, nil
}

// ListAchievementsBetween returns achievement unlocks in a time range.
func (s *EngagementStore) ListAchievementsBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]engagement.AchievementUnlock, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.code, a.name, a.description, a.icon, ua.unlocked_at
		FROM user_achievements ua
		JOIN achievements a ON a.code = ua.achievement_code
		WHERE ua.user_id = $1 AND ua.unlocked_at >= $2 AND ua.unlocked_at < $3
		ORDER BY ua.unlocked_at, a.sort_order
	`, userID, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	unlocks := make([]engagement.AchievementUnlock, 0)
	for rows.Next() {
		var unlock engagement.AchievementUnlock
		if err := rows.Scan(&unlock.Code, &unlock.Name, &unlock.Description, &unlock.Icon, &unlock.UnlockedAt); err != nil {
			return nil, err
		}
		unlock.UnlockedAt = unlock.UnlockedAt.UTC()
		unlocks = append(unlocks, unlock)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return unlocks, nil
}

// RecordAchievementUnlock inserts a new unlock, grants +25 XP, and creates an
// in-app notification atomically. Existing unlocks are a no-op.
func (s *EngagementStore) RecordAchievementUnlock(ctx context.Context, userID uuid.UUID, code string, now time.Time) (bool, error) {
	inserted := false
	err := s.tx.WithTx(ctx, func(db DBTX) error {
		tag, err := db.Exec(ctx, `
			INSERT INTO user_achievements (user_id, achievement_code, unlocked_at)
			VALUES ($1, $2, $3)
			ON CONFLICT (user_id, achievement_code) DO NOTHING
		`, userID, code, now.UTC())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		inserted = true
		if _, err := db.Exec(ctx, `
			INSERT INTO xp_ledger (user_id, amount, source_type, source_key, created_at)
			VALUES ($1, $2, 'achievement_unlocked', $3, $4)
			ON CONFLICT (user_id, source_type, source_key) DO NOTHING
		`, userID, engagement.XPAchievement, code, now.UTC()); err != nil {
			return err
		}
		notificationID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		data, err := json.Marshal(map[string]string{"achievement_code": code})
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO notifications (
				id, user_id, type, channel, status, data, created_at
			)
			VALUES ($1, $2, 'achievement_unlocked', 'in_app', 'sent', $3::jsonb, $4)
		`, notificationID, userID, string(data), now.UTC()); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return inserted, nil
}

// ListAccountMatches returns the player's valid matches in canonical
// submitted_at order with win and explicit-confirmation information.
func (s *EngagementStore) ListAccountMatches(ctx context.Context, userID uuid.UUID) ([]engagement.AccountMatch, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.id, COALESCE(m.submitted_at, m.valid_at, m.created_at),
			COALESCE(m.valid_at, m.created_at),
			COALESCE(m.score::text, '{}'), me.side, m.confirmed_by,
			EXISTS (
				SELECT 1 FROM match_participants sub
				WHERE sub.match_id = m.id AND sub.user_id = m.submitted_by
					AND sub.side <> me.side
			) AS opposing_submitter
		FROM matches m
		JOIN match_participants me ON me.match_id = m.id AND me.user_id = $1
		WHERE m.state = 'valid'
		ORDER BY COALESCE(m.submitted_at, m.valid_at, m.created_at), m.id
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]engagement.AccountMatch, 0)
	for rows.Next() {
		var (
			row               engagement.AccountMatch
			scoreText         string
			side              string
			confirmedBy       pgtype.UUID
			opposingSubmitter bool
			submittedAt       time.Time
			validAt           time.Time
		)
		if err := rows.Scan(&row.MatchID, &submittedAt, &validAt, &scoreText, &side, &confirmedBy, &opposingSubmitter); err != nil {
			return nil, err
		}
		final := parseFinalScore(scoreText)
		row.SubmittedAt = submittedAt.UTC()
		row.ValidAt = validAt.UTC()
		row.Won = sideWon(side, final)
		row.ConfirmedOpposing = confirmedBy.Valid && uuid.UUID(confirmedBy.Bytes) == userID && opposingSubmitter
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

func sideWon(side string, final [2]int) bool {
	if final[0] == final[1] {
		return false
	}
	if side == "A" {
		return final[0] > final[1]
	}
	return final[1] > final[0]
}

// AwardXP inserts an idempotent XP ledger gain.
func (s *EngagementStore) AwardXP(ctx context.Context, userID uuid.UUID, amount int, sourceType, sourceKey string, createdAt time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `
		INSERT INTO xp_ledger (user_id, amount, source_type, source_key, created_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (user_id, source_type, source_key) DO NOTHING
	`, userID, amount, sourceType, sourceKey, createdAt.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// SumXP returns the player's total private XP.
func (s *EngagementStore) SumXP(ctx context.Context, userID uuid.UUID) (int, error) {
	var total int
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount), 0)::int FROM xp_ledger WHERE user_id = $1
	`, userID).Scan(&total)
	return total, err
}

// SumXPEarnedBetween sums XP ledger gains in a time range.
func (s *EngagementStore) SumXPEarnedBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) (int, error) {
	var total int
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount), 0)::int
		FROM xp_ledger
		WHERE user_id = $1 AND created_at >= $2 AND created_at < $3
	`, userID, from.UTC(), to.UTC()).Scan(&total)
	return total, err
}

// ListXPGains returns recent XP ledger entries newest first.
func (s *EngagementStore) ListXPGains(ctx context.Context, userID uuid.UUID, limit int) ([]engagement.Gain, error) {
	rows, err := s.db.Query(ctx, `
		SELECT amount, source_type, source_key, created_at
		FROM xp_ledger
		WHERE user_id = $1
		ORDER BY created_at DESC, source_type, source_key
		LIMIT $2
	`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	gains := make([]engagement.Gain, 0)
	for rows.Next() {
		var (
			gain      engagement.Gain
			createdAt time.Time
		)
		if err := rows.Scan(&gain.Amount, &gain.SourceType, &gain.SourceKey, &createdAt); err != nil {
			return nil, err
		}
		if gain.SourceType == "achievement_unlocked" {
			value := gain.SourceKey
			gain.AchievementCode = &value
		} else if matchID, parseErr := uuid.Parse(gain.SourceKey); parseErr == nil {
			gain.MatchID = &matchID
		}
		gain.CreatedAt = createdAt.UTC()
		gains = append(gains, gain)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return gains, nil
}

// ListOpponentMeetings returns valid non-disputed opponent meetings for
// rivalries and head-to-head snippets.
func (s *EngagementStore) ListOpponentMeetings(ctx context.Context, userID uuid.UUID, groupID *uuid.UUID, sport, format string) ([]engagement.OpponentMeeting, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.id, m.group_id, m.sport, m.format, m.submitted_at, m.valid_at,
			opp.user_id, opp_user.name, me.side, COALESCE(m.score::text, '{}')
		FROM matches m
		JOIN match_participants me ON me.match_id = m.id AND me.user_id = $1
		JOIN match_participants opp ON opp.match_id = m.id AND opp.side <> me.side
		JOIN users opp_user ON opp_user.id = opp.user_id
		WHERE m.state = 'valid' AND m.submitted_at IS NOT NULL AND m.valid_at IS NOT NULL
			AND NOT EXISTS (
				SELECT 1 FROM match_disputes d
				WHERE d.match_id = m.id AND d.status = 'open'
			)
			AND ($2::uuid IS NULL OR m.group_id = $2)
			AND ($3::text = '' OR m.sport = $3)
			AND ($4::text = '' OR m.format = $4)
		ORDER BY m.valid_at, m.id, opp.user_id
	`, userID, nullableUUID(groupID), sport, format)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	meetings := make([]engagement.OpponentMeeting, 0)
	for rows.Next() {
		var (
			meeting     engagement.OpponentMeeting
			submittedAt time.Time
			validAt     time.Time
			side        string
			scoreText   string
		)
		if err := rows.Scan(&meeting.MatchID, &meeting.GroupID, &meeting.Sport, &meeting.Format,
			&submittedAt, &validAt, &meeting.OpponentID, &meeting.OpponentName, &side, &scoreText); err != nil {
			return nil, err
		}
		meeting.SubmittedAt = submittedAt.UTC()
		meeting.ValidAt = validAt.UTC()
		meeting.Won = sideWon(side, parseFinalScore(scoreText))
		meetings = append(meetings, meeting)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return meetings, nil
}

// ListPlayerMatchTimes returns submitted_at of every non-voided match for
// weekly streak calculations.
func (s *EngagementStore) ListPlayerMatchTimes(ctx context.Context, userID uuid.UUID) ([]time.Time, error) {
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT m.submitted_at
		FROM matches m
		JOIN match_participants me ON me.match_id = m.id AND me.user_id = $1
		WHERE m.submitted_at IS NOT NULL
			AND m.state IN ('pending', 'disputed', 'valid')
		ORDER BY m.submitted_at
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	times := make([]time.Time, 0)
	for rows.Next() {
		var at time.Time
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		times = append(times, at.UTC())
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return times, nil
}

// ListPlayerMatchesBetween returns player match details in a valid_at window.
func (s *EngagementStore) ListPlayerMatchesBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]engagement.PlayerMatch, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.id, m.group_id, g.name, m.sport, m.format, m.valid_at,
			m.friendly, COALESCE(m.score::text, '{}'), me.side,
			COALESCE(array_agg(pu.name ORDER BY pu.name) FILTER (WHERE p.user_id <> $1), '{}'::text[])
		FROM matches m
		JOIN groups g ON g.id = m.group_id
		JOIN match_participants me ON me.match_id = m.id AND me.user_id = $1
		JOIN match_participants p ON p.match_id = m.id
		JOIN users pu ON pu.id = p.user_id
		WHERE m.state = 'valid' AND m.valid_at >= $2 AND m.valid_at < $3
			AND NOT EXISTS (
				SELECT 1 FROM match_disputes d
				WHERE d.match_id = m.id AND d.status = 'open'
			)
		GROUP BY m.id, g.name, me.side
		ORDER BY m.valid_at, m.id
	`, userID, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]engagement.PlayerMatch, 0)
	for rows.Next() {
		var (
			match     engagement.PlayerMatch
			validAt   time.Time
			scoreText string
		)
		if err := rows.Scan(&match.MatchID, &match.GroupID, &match.GroupName,
			&match.Sport, &match.Format, &validAt, &match.Friendly,
			&scoreText, &match.Side, &match.OpponentNames); err != nil {
			return nil, err
		}
		match.ValidAt = validAt.UTC()
		match.Final = parseFinalScore(scoreText)
		result = append(result, match)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ListPlayerMatchRatingChangesBetween returns per-match rating deltas for a
// player within a valid_at window.
func (s *EngagementStore) ListPlayerMatchRatingChangesBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]engagement.MatchRatingDelta, error) {
	rows, err := s.db.Query(ctx, `
		SELECT m.id, m.group_id, g.name, m.sport, m.format, m.valid_at,
			(rc.after - rc.before)::int
		FROM rating_changes rc
		JOIN matches m ON m.id = rc.match_id
		JOIN groups g ON g.id = m.group_id
		WHERE rc.user_id = $1 AND m.state = 'valid' AND NOT m.friendly
			AND m.valid_at >= $2 AND m.valid_at < $3
			AND NOT EXISTS (
				SELECT 1 FROM match_disputes d
				WHERE d.match_id = m.id AND d.status = 'open'
			)
		ORDER BY m.valid_at, m.id
	`, userID, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]engagement.MatchRatingDelta, 0)
	for rows.Next() {
		var (
			row     engagement.MatchRatingDelta
			validAt time.Time
		)
		if err := rows.Scan(&row.MatchID, &row.GroupID, &row.GroupName, &row.Sport,
			&row.Format, &validAt, &row.Delta); err != nil {
			return nil, err
		}
		row.ValidAt = validAt.UTC()
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ListNotifications returns recent in-app notifications newest first.
func (s *EngagementStore) ListNotifications(ctx context.Context, userID uuid.UUID, limit int) ([]engagement.Notification, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, type, match_id, COALESCE(data::text, '{}'), created_at, read_at
		FROM notifications
		WHERE user_id = $1 AND channel = 'in_app'
		ORDER BY created_at DESC, id DESC
		LIMIT $2
	`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]engagement.Notification, 0)
	for rows.Next() {
		var (
			item      engagement.Notification
			matchID   pgtype.UUID
			dataText  string
			createdAt time.Time
			readAt    pgtype.Timestamptz
		)
		if err := rows.Scan(&item.ID, &item.Type, &matchID, &dataText, &createdAt, &readAt); err != nil {
			return nil, err
		}
		item.MatchID = uuidPtr(matchID)
		if dataText == "" {
			dataText = "{}"
		}
		item.Data = json.RawMessage(dataText)
		item.CreatedAt = createdAt.UTC()
		item.ReadAt = timePtr(readAt)
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, nil
}

// CountUnreadNotifications counts all unread in-app notifications for a user,
// including match notifications from groups they have left.
func (s *EngagementStore) CountUnreadNotifications(ctx context.Context, userID uuid.UUID) (int, error) {
	var count int
	err := s.db.QueryRow(ctx, `
		SELECT count(*)
		FROM notifications
		WHERE user_id = $1 AND channel = 'in_app' AND read_at IS NULL
	`, userID).Scan(&count)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// MarkNotificationRead marks one in-app notification read for its owner.
func (s *EngagementStore) MarkNotificationRead(ctx context.Context, userID, notificationID uuid.UUID, now time.Time) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE notifications
		SET read_at = COALESCE(read_at, $3)
		WHERE id = $1 AND user_id = $2 AND channel = 'in_app'
	`, notificationID, userID, now.UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return service.ErrNotFound
	}
	return nil
}

// insertMatchNotifications writes one in-app notification per recipient in the
// caller's transaction. The match transition is the idempotency boundary: this
// helper only runs when the transition actually changes state.
func insertMatchNotifications(ctx context.Context, db DBTX, matchID uuid.UUID, notificationType string, recipients []uuid.UUID, now time.Time) error {
	if len(recipients) == 0 {
		return nil
	}
	data, err := json.Marshal(map[string]string{"match_id": matchID.String()})
	if err != nil {
		return err
	}
	seen := make(map[uuid.UUID]struct{}, len(recipients))
	for _, userID := range recipients {
		if userID == uuid.Nil {
			continue
		}
		if _, exists := seen[userID]; exists {
			continue
		}
		seen[userID] = struct{}{}
		notificationID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `
			INSERT INTO notifications (
				id, user_id, match_id, type, channel, status, data, created_at
			)
			VALUES ($1, $2, $3, $4, 'in_app', 'sent', $5::jsonb, $6)
		`, notificationID, userID, matchID, notificationType, string(data), now.UTC()); err != nil {
			return err
		}
	}
	return nil
}

// GetMatchEngagementContext loads the state needed by engagement jobs.
func (s *EngagementStore) GetMatchEngagementContext(ctx context.Context, matchID uuid.UUID) (engagement.MatchEngagementContext, error) {
	var (
		result      engagement.MatchEngagementContext
		validAt     pgtype.Timestamptz
		submittedBy pgtype.UUID
		confirmedBy pgtype.UUID
		scoreText   string
	)
	err := s.db.QueryRow(ctx, `
		SELECT id, group_id, sport, format, friendly, state, valid_at,
			submitted_by, confirmed_by, COALESCE(score::text, '{}')
		FROM matches
		WHERE id = $1
	`, matchID).Scan(&result.MatchID, &result.GroupID, &result.Sport, &result.Format,
		&result.Friendly, &result.State, &validAt, &submittedBy, &confirmedBy, &scoreText)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return engagement.MatchEngagementContext{}, service.ErrNotFound
		}
		return engagement.MatchEngagementContext{}, err
	}
	result.ValidAt = timePtr(validAt)
	result.SubmittedBy = uuidPtr(submittedBy)
	result.ConfirmedBy = uuidPtr(confirmedBy)
	result.Final = parseFinalScore(scoreText)

	rows, err := s.db.Query(ctx, `
		SELECT user_id, side
		FROM match_participants
		WHERE match_id = $1
		ORDER BY side, user_id
	`, matchID)
	if err != nil {
		return engagement.MatchEngagementContext{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var participant engagement.MatchParticipant
		if err := rows.Scan(&participant.UserID, &participant.Side); err != nil {
			return engagement.MatchEngagementContext{}, err
		}
		result.Participants = append(result.Participants, participant)
	}
	if err := rows.Err(); err != nil {
		return engagement.MatchEngagementContext{}, err
	}
	return result, nil
}

// GetMatchRivalryContext returns a match's rivalry dimensions and whether the
// user participated.
func (s *EngagementStore) GetMatchRivalryContext(ctx context.Context, matchID, userID uuid.UUID) (uuid.UUID, string, string, bool, error) {
	var (
		groupID     uuid.UUID
		sport       string
		format      string
		participant bool
	)
	err := s.db.QueryRow(ctx, `
		SELECT m.group_id, m.sport, m.format,
			EXISTS (
				SELECT 1 FROM match_participants mp
				WHERE mp.match_id = m.id AND mp.user_id = $2
			)
		FROM matches m
		WHERE m.id = $1
	`, matchID, userID).Scan(&groupID, &sport, &format, &participant)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, "", "", false, service.ErrNotFound
		}
		return uuid.Nil, "", "", false, err
	}
	return groupID, sport, format, participant, nil
}

// ListValidMatchIDs lists all valid matches for backfill processing in
// agreement order.
func (s *EngagementStore) ListValidMatchIDs(ctx context.Context) ([]uuid.UUID, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id FROM matches WHERE state = 'valid'
		ORDER BY COALESCE(valid_at, created_at), id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]uuid.UUID, 0)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ListExplicitConfirmations lists explicit opposing confirmations on valid
// matches for backfill processing in agreement order.
func (s *EngagementStore) ListExplicitConfirmations(ctx context.Context) ([]engagement.ConfirmationRef, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, confirmed_by
		FROM matches
		WHERE state = 'valid' AND confirmed_by IS NOT NULL
		ORDER BY COALESCE(valid_at, created_at), id
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make([]engagement.ConfirmationRef, 0)
	for rows.Next() {
		var ref engagement.ConfirmationRef
		if err := rows.Scan(&ref.MatchID, &ref.UserID); err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, rows.Err()
}
