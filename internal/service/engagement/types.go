// Package engagement implements private account-level XP, achievements,
// streaks, weekly recaps, rivalries, profiles and in-app notifications.
package engagement

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service/policy"
)

// XP amounts and level constants (ADR 0039).
const (
	XPValidMatch           = 10
	XPWin                  = 5
	XPExplicitConfirmation = 2
	XPAchievement          = 25
	XPLevelUnit            = 100
)

// Achievement unlock types.
const (
	CriteriaValidMatches          = "valid_matches"
	CriteriaWins                  = "wins"
	CriteriaWinStreak             = "win_streak"
	CriteriaExplicitConfirmations = "explicit_confirmations"
)

// Gain is one XP ledger entry.
type Gain struct {
	Amount          int        `json:"amount"`
	SourceType      string     `json:"source_type"`
	SourceKey       string     `json:"source_key"`
	MatchID         *uuid.UUID `json:"match_id,omitempty"`
	AchievementCode *string    `json:"achievement_code,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

// Progress is the private XP summary returned to its owner.
type Progress struct {
	Total       int    `json:"total"`
	Level       int    `json:"level"`
	LevelFloor  int    `json:"level_floor"`
	NextLevelAt int    `json:"next_level_at"`
	Progress    int    `json:"progress"`
	LevelSpan   int    `json:"level_span"`
	Recent      []Gain `json:"recent"`
}

// Achievement is one catalog entry with unlock state and live progress.
type Achievement struct {
	Code         string     `json:"code"`
	Name         string     `json:"name"`
	Description  string     `json:"description"`
	Icon         string     `json:"icon"`
	CriteriaType string     `json:"criteria_type"`
	Threshold    int        `json:"threshold"`
	SortOrder    int        `json:"sort_order"`
	Unlocked     bool       `json:"unlocked"`
	UnlockedAt   *time.Time `json:"unlocked_at"`
	Progress     int        `json:"progress"`
}

// AchievementList is the owner's full catalog view.
type AchievementList struct {
	Achievements []Achievement `json:"achievements"`
}

// Rival is one opponent in the player's private head-to-head list.
type Rival struct {
	UserID     uuid.UUID `json:"user_id"`
	Name       string    `json:"name"`
	Meetings   int       `json:"meetings"`
	Wins       int       `json:"wins"`
	Losses     int       `json:"losses"`
	LastPlayed time.Time `json:"last_played"`
}

// Nemesis is the opponent a player has lost to most in a context.
type Nemesis struct {
	UserID   uuid.UUID `json:"user_id"`
	Name     string    `json:"name"`
	Losses   int       `json:"losses"`
	Meetings int       `json:"meetings"`
}

// Rivalries is the private view for one group, sport and format.
type Rivalries struct {
	GroupID uuid.UUID `json:"group_id"`
	Sport   string    `json:"sport"`
	Format  string    `json:"format"`
	Rivals  []Rival   `json:"rivals"`
	Nemesis *Nemesis  `json:"nemesis"`
}

// Streak is the player's current and longest weekly streak.
type Streak struct {
	Timezone            string `json:"timezone"`
	WeekStart           string `json:"week_start"`
	CurrentStreak       int    `json:"current_streak"`
	LongestStreak       int    `json:"longest_streak"`
	CurrentWeekHasMatch bool   `json:"current_week_has_match"`
	AtRisk              bool   `json:"at_risk"`
}

// RatingDelta aggregates rated rating changes within a week for one context.
type RatingDelta struct {
	GroupID   uuid.UUID `json:"group_id"`
	GroupName string    `json:"group_name"`
	Sport     string    `json:"sport"`
	Format    string    `json:"format"`
	Delta     int       `json:"delta"`
	Matches   int       `json:"matches"`
}

// AchievementUnlock is one achievement unlocked in a week.
type AchievementUnlock struct {
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Icon        string    `json:"icon"`
	UnlockedAt  time.Time `json:"unlocked_at"`
}

// BestWin is the rated win with the largest positive rating gain in a week.
type BestWin struct {
	MatchID     uuid.UUID `json:"match_id"`
	GroupID     uuid.UUID `json:"group_id"`
	GroupName   string    `json:"group_name"`
	Sport       string    `json:"sport"`
	Format      string    `json:"format"`
	RatingDelta int       `json:"rating_delta"`
	Final       [2]int    `json:"final"`
	Opponents   []string  `json:"opponents"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// NemesisChange describes a nemesis change within a week for one context.
type NemesisChange struct {
	GroupID   uuid.UUID `json:"group_id"`
	GroupName string    `json:"group_name"`
	Sport     string    `json:"sport"`
	Format    string    `json:"format"`
	Before    *Nemesis  `json:"before"`
	After     *Nemesis  `json:"after"`
}

// Recap is the in-app weekly recap in the player's local Monday-Sunday week.
type Recap struct {
	WeekStart      string              `json:"week_start"`
	WeekEnd        string              `json:"week_end"`
	StartsAt       time.Time           `json:"starts_at"`
	EndsAt         time.Time           `json:"ends_at"`
	Timezone       string              `json:"timezone"`
	HasMatches     bool                `json:"has_matches"`
	Matches        int                 `json:"matches"`
	Wins           int                 `json:"wins"`
	Losses         int                 `json:"losses"`
	XPEarned       int                 `json:"xp_earned"`
	RatingDeltas   []RatingDelta       `json:"rating_deltas"`
	Achievements   []AchievementUnlock `json:"achievements"`
	BestWin        *BestWin            `json:"best_win"`
	NemesisChanges []NemesisChange     `json:"nemesis_changes"`
}

// Profile is the viewer-specific profile response. Locked achievements with
// progress are included only for the owner; other viewers see unlocked badges.
type Profile struct {
	UserID       uuid.UUID     `json:"user_id"`
	Name         string        `json:"name"`
	Avatar       *string       `json:"avatar"`
	IsOwner      bool          `json:"is_owner"`
	Achievements []Achievement `json:"achievements"`
}

// Notification is an in-app notification row.
type Notification struct {
	ID        uuid.UUID       `json:"id"`
	Type      string          `json:"type"`
	MatchID   *uuid.UUID      `json:"match_id"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
	ReadAt    *time.Time      `json:"read_at"`
}

// CatalogEntry is a seeded achievement definition.
type CatalogEntry struct {
	Code         string
	Name         string
	Description  string
	Icon         string
	CriteriaType string
	Threshold    int
	SortOrder    int
}

// CriteriaSnapshot is the account-level criteria state evaluated from history.
type CriteriaSnapshot struct {
	ValidMatches          int
	Wins                  int
	LongestWinStreak      int
	ExplicitConfirmations int
}

// ProgressFor evaluates a catalog entry against a criteria snapshot.
func (s CriteriaSnapshot) ProgressFor(entry CatalogEntry) int {
	var value int
	switch entry.CriteriaType {
	case CriteriaValidMatches:
		value = s.ValidMatches
	case CriteriaWins:
		value = s.Wins
	case CriteriaWinStreak:
		value = s.LongestWinStreak
	case CriteriaExplicitConfirmations:
		value = s.ExplicitConfirmations
	default:
		value = 0
	}
	if value < 0 {
		return 0
	}
	return value
}

// AccountMatch is one valid match in a player's ordered account history.
type AccountMatch struct {
	MatchID           uuid.UUID
	SubmittedAt       time.Time
	Won               bool
	ConfirmedOpposing bool
}

// OpponentMeeting is one opponent meeting from a valid non-disputed match.
type OpponentMeeting struct {
	MatchID      uuid.UUID
	GroupID      uuid.UUID
	Sport        string
	Format       string
	SubmittedAt  time.Time
	OpponentID   uuid.UUID
	OpponentName string
	Won          bool
}

// PlayerMatch is one valid non-disputed match for recap counting.
type PlayerMatch struct {
	MatchID       uuid.UUID
	GroupID       uuid.UUID
	GroupName     string
	Sport         string
	Format        string
	SubmittedAt   time.Time
	Friendly      bool
	Final         [2]int
	Side          string
	OpponentNames []string
}

// MatchRatingDelta is one player's rating change for a rated match.
type MatchRatingDelta struct {
	MatchID     uuid.UUID
	GroupID     uuid.UUID
	GroupName   string
	Sport       string
	Format      string
	SubmittedAt time.Time
	Delta       int
}

// MatchParticipant is one participant of a match for engagement processing.
type MatchParticipant struct {
	UserID uuid.UUID
	Side   string
}

// MatchEngagementContext is the match state needed by engagement jobs.
type MatchEngagementContext struct {
	MatchID      uuid.UUID
	GroupID      uuid.UUID
	Sport        string
	Format       string
	Friendly     bool
	State        string
	ValidAt      *time.Time
	SubmittedBy  *uuid.UUID
	ConfirmedBy  *uuid.UUID
	Final        [2]int
	Participants []MatchParticipant
}

// ConfirmationRef references an explicit confirmation to backfill.
type ConfirmationRef struct {
	MatchID uuid.UUID
	UserID  uuid.UUID
}

// Store is the persistence surface needed by engagement services and jobs.
type Store interface {
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
	GetUserTimezone(ctx context.Context, userID uuid.UUID) (string, error)
	GetProfileCard(ctx context.Context, userID uuid.UUID) (Profile, error)
	CanViewProfile(ctx context.Context, viewerID, targetID uuid.UUID) (bool, error)
	ListAchievements(ctx context.Context) ([]CatalogEntry, error)
	ListUserAchievements(ctx context.Context, userID uuid.UUID) (map[string]time.Time, error)
	ListAchievementsBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]AchievementUnlock, error)
	RecordAchievementUnlock(ctx context.Context, userID uuid.UUID, code string, now time.Time) (bool, error)
	ListAccountMatches(ctx context.Context, userID uuid.UUID) ([]AccountMatch, error)
	AwardXP(ctx context.Context, userID uuid.UUID, amount int, sourceType, sourceKey string, matchID *uuid.UUID, achievementCode *string, createdAt time.Time) (bool, error)
	SumXP(ctx context.Context, userID uuid.UUID) (int, error)
	SumXPEarnedBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) (int, error)
	ListXPGains(ctx context.Context, userID uuid.UUID, limit int) ([]Gain, error)
	ListOpponentMeetings(ctx context.Context, userID uuid.UUID, groupID *uuid.UUID, sport, format string) ([]OpponentMeeting, error)
	ListPlayerValidMatchTimes(ctx context.Context, userID uuid.UUID) ([]time.Time, error)
	ListPlayerMatchesBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]PlayerMatch, error)
	ListPlayerMatchRatingChangesBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]MatchRatingDelta, error)
	ListNotifications(ctx context.Context, userID uuid.UUID, limit int) ([]Notification, error)
	MarkNotificationRead(ctx context.Context, userID, notificationID uuid.UUID, now time.Time) error
	GetMatchEngagementContext(ctx context.Context, matchID uuid.UUID) (MatchEngagementContext, error)
	GetMatchRivalryContext(ctx context.Context, matchID, userID uuid.UUID) (groupID uuid.UUID, sport, format string, participant bool, err error)
	ListValidMatchIDs(ctx context.Context) ([]uuid.UUID, error)
	ListExplicitConfirmations(ctx context.Context) ([]ConfirmationRef, error)
	ListActiveUserIDs(ctx context.Context) ([]uuid.UUID, error)
}
