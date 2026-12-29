package engagement

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	"github.com/adrinand/tabclash-api/internal/service/ratings"
)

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
	AwardXP(ctx context.Context, userID uuid.UUID, amount int, sourceType, sourceKey string, createdAt time.Time) (bool, error)
	SumXP(ctx context.Context, userID uuid.UUID) (int, error)
	SumXPEarnedBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) (int, error)
	ListXPGains(ctx context.Context, userID uuid.UUID, limit int) ([]Gain, error)
	ListOpponentMeetings(ctx context.Context, userID uuid.UUID, groupID *uuid.UUID, sport, format string) ([]OpponentMeeting, error)
	ListPlayerMatchTimes(ctx context.Context, userID uuid.UUID) ([]time.Time, error)
	ListPlayerMatchesBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]PlayerMatch, error)
	ListPlayerMatchRatingChangesBetween(ctx context.Context, userID uuid.UUID, from, to time.Time) ([]MatchRatingDelta, error)
	ListNotifications(ctx context.Context, userID uuid.UUID, limit int) ([]Notification, error)
	CountUnreadNotifications(ctx context.Context, userID uuid.UUID) (int, error)
	MarkNotificationRead(ctx context.Context, userID, notificationID uuid.UUID, now time.Time) error
	GetMatchEngagementContext(ctx context.Context, matchID uuid.UUID) (MatchEngagementContext, error)
	GetMatchRivalryContext(ctx context.Context, matchID, userID uuid.UUID) (groupID uuid.UUID, sport, format string, participant bool, err error)
	ListValidMatchIDs(ctx context.Context) ([]uuid.UUID, error)
	ListExplicitConfirmations(ctx context.Context) ([]ConfirmationRef, error)
}

// Service implements engagement reads and job-driven unlocks.
type Service struct {
	store Store
	now   func() time.Time
}

// NewService constructs an engagement Service.
func NewService(store Store) *Service {
	return &Service{store: store, now: time.Now}
}

// XP returns the private XP summary and recent gains for the player.
func (s *Service) XP(ctx context.Context, userID uuid.UUID) (Progress, error) {
	if userID == uuid.Nil {
		return Progress{}, service.ErrUnauthenticated
	}
	total, err := s.store.SumXP(ctx, userID)
	if err != nil {
		return Progress{}, err
	}
	recent, err := s.store.ListXPGains(ctx, userID, 20)
	if err != nil {
		return Progress{}, err
	}
	level := int(math.Floor(math.Sqrt(float64(total)/float64(XPLevelUnit)))) + 1
	if level < 1 {
		level = 1
	}
	floor := XPLevelUnit * (level - 1) * (level - 1)
	next := XPLevelUnit * level * level
	return Progress{
		Total:       total,
		Level:       level,
		LevelFloor:  floor,
		NextLevelAt: next,
		Progress:    total - floor,
		LevelSpan:   next - floor,
		Recent:      recent,
	}, nil
}

// Achievements returns the full catalog with permanent unlocks and live
// progress for the owner.
func (s *Service) Achievements(ctx context.Context, userID uuid.UUID) (AchievementList, error) {
	if userID == uuid.Nil {
		return AchievementList{}, service.ErrUnauthenticated
	}
	entries, err := s.store.ListAchievements(ctx)
	if err != nil {
		return AchievementList{}, err
	}
	unlocked, err := s.store.ListUserAchievements(ctx, userID)
	if err != nil {
		return AchievementList{}, err
	}
	history, err := s.store.ListAccountMatches(ctx, userID)
	if err != nil {
		return AchievementList{}, err
	}
	snapshot := snapshotFromHistory(history)
	items := make([]Achievement, 0, len(entries))
	for _, entry := range entries {
		progress := snapshot.ProgressFor(entry)
		if progress > entry.Threshold {
			progress = entry.Threshold
		}
		item := Achievement{
			Code:         entry.Code,
			Name:         entry.Name,
			Description:  entry.Description,
			Icon:         entry.Icon,
			CriteriaType: entry.CriteriaType,
			Threshold:    entry.Threshold,
			SortOrder:    entry.SortOrder,
			Progress:     progress,
		}
		if at, ok := unlocked[entry.Code]; ok {
			item.Unlocked = true
			value := at
			item.UnlockedAt = &value
			item.Progress = entry.Threshold
		}
		items = append(items, item)
	}
	return AchievementList{Achievements: items}, nil
}

// Profile returns unlocked badges to viewers and the full catalog with live
// progress to the owner.
func (s *Service) Profile(ctx context.Context, viewerID, targetID uuid.UUID) (Profile, error) {
	if viewerID == uuid.Nil {
		return Profile{}, service.ErrUnauthenticated
	}
	if targetID == uuid.Nil {
		return Profile{}, service.ErrNotFound
	}
	card, err := s.store.GetProfileCard(ctx, targetID)
	if err != nil {
		return Profile{}, err
	}
	isOwner := viewerID == targetID
	if !isOwner {
		allowed, err := s.store.CanViewProfile(ctx, viewerID, targetID)
		if err != nil {
			return Profile{}, err
		}
		if !allowed {
			return Profile{}, service.ErrNotFound
		}
	}
	entries, err := s.store.ListAchievements(ctx)
	if err != nil {
		return Profile{}, err
	}
	unlocked, err := s.store.ListUserAchievements(ctx, targetID)
	if err != nil {
		return Profile{}, err
	}
	var snapshot CriteriaSnapshot
	if isOwner {
		history, err := s.store.ListAccountMatches(ctx, targetID)
		if err != nil {
			return Profile{}, err
		}
		snapshot = snapshotFromHistory(history)
	}
	items := make([]Achievement, 0, len(entries))
	for _, entry := range entries {
		at, ok := unlocked[entry.Code]
		if !isOwner && !ok {
			continue
		}
		item := Achievement{
			Code:         entry.Code,
			Name:         entry.Name,
			Description:  entry.Description,
			Icon:         entry.Icon,
			CriteriaType: entry.CriteriaType,
			Threshold:    entry.Threshold,
			SortOrder:    entry.SortOrder,
			Unlocked:     ok,
		}
		if ok {
			value := at
			item.UnlockedAt = &value
			item.Progress = entry.Threshold
		} else {
			progress := snapshot.ProgressFor(entry)
			if progress > entry.Threshold {
				progress = entry.Threshold
			}
			item.Progress = progress
		}
		items = append(items, item)
	}
	return Profile{
		UserID:       card.UserID,
		Name:         card.Name,
		Avatar:       card.Avatar,
		IsOwner:      isOwner,
		Achievements: items,
	}, nil
}

// Rivalries returns the signed-in player's private top rivals and nemesis for
// one group, sport and format.
func (s *Service) Rivalries(ctx context.Context, actorID, groupID uuid.UUID, sport, format string) (Rivalries, error) {
	if actorID == uuid.Nil {
		return Rivalries{}, service.ErrUnauthenticated
	}
	if err := ratings.ValidateSportFormat(sport, format); err != nil {
		return Rivalries{}, err
	}
	if _, ok, err := s.store.GetMembership(ctx, groupID, actorID); err != nil {
		return Rivalries{}, err
	} else if !ok {
		return Rivalries{}, service.ErrNotFound
	}
	return s.rivalriesFor(ctx, actorID, groupID, sport, format)
}

func (s *Service) rivalriesFor(ctx context.Context, userID, groupID uuid.UUID, sport, format string) (Rivalries, error) {
	meetings, err := s.store.ListOpponentMeetings(ctx, userID, &groupID, sport, format)
	if err != nil {
		return Rivalries{}, err
	}
	rivals := topRivals(meetings, 3)
	result := Rivalries{
		GroupID: groupID,
		Sport:   sport,
		Format:  format,
		Rivals:  rivals,
		Nemesis: computeNemesis(meetings),
	}
	return result, nil
}

// MatchHeadToHead implements matches.HeadToHeadProvider, returning the
// player's own-perspective snippet only when they participated in the match.
func (s *Service) MatchHeadToHead(ctx context.Context, actorID, matchID uuid.UUID) (*matches.HeadToHeadSnippet, error) {
	if actorID == uuid.Nil || matchID == uuid.Nil {
		return nil, nil
	}
	groupID, sport, format, participant, err := s.store.GetMatchRivalryContext(ctx, matchID, actorID)
	if err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if !participant {
		return nil, nil
	}
	rivalries, err := s.rivalriesFor(ctx, actorID, groupID, sport, format)
	if err != nil {
		return nil, err
	}
	opponents := make([]matches.RivalryOpponent, 0, len(rivalries.Rivals))
	for _, rival := range rivalries.Rivals {
		opponents = append(opponents, matches.RivalryOpponent{
			UserID:   rival.UserID,
			Name:     rival.Name,
			Meetings: rival.Meetings,
			Wins:     rival.Wins,
			Losses:   rival.Losses,
		})
	}
	return &matches.HeadToHeadSnippet{
		GroupID:   groupID,
		Sport:     sport,
		Format:    format,
		Opponents: opponents,
	}, nil
}

func topRivals(meetings []OpponentMeeting, limit int) []Rival {
	type aggregate struct {
		rival Rival
	}
	byOpponent := make(map[uuid.UUID]*aggregate)
	for _, meeting := range meetings {
		entry, ok := byOpponent[meeting.OpponentID]
		if !ok {
			entry = &aggregate{rival: Rival{
				UserID: meeting.OpponentID,
				Name:   meeting.OpponentName,
			}}
			byOpponent[meeting.OpponentID] = entry
		}
		entry.rival.Meetings++
		if meeting.Won {
			entry.rival.Wins++
		} else {
			entry.rival.Losses++
		}
		if meeting.SubmittedAt.After(entry.rival.LastPlayed) {
			entry.rival.LastPlayed = meeting.SubmittedAt
		}
	}
	rivals := make([]Rival, 0, len(byOpponent))
	for _, entry := range byOpponent {
		rivals = append(rivals, entry.rival)
	}
	sort.Slice(rivals, func(i, j int) bool {
		if rivals[i].Meetings != rivals[j].Meetings {
			return rivals[i].Meetings > rivals[j].Meetings
		}
		if rivals[i].Wins != rivals[j].Wins {
			return rivals[i].Wins > rivals[j].Wins
		}
		if rivals[i].Name != rivals[j].Name {
			return rivals[i].Name < rivals[j].Name
		}
		return rivals[i].UserID.String() < rivals[j].UserID.String()
	})
	if len(rivals) > limit {
		rivals = rivals[:limit]
	}
	return rivals
}

func computeNemesis(meetings []OpponentMeeting) *Nemesis {
	type aggregate struct {
		nemesis Nemesis
	}
	byOpponent := make(map[uuid.UUID]*aggregate)
	for _, meeting := range meetings {
		entry, ok := byOpponent[meeting.OpponentID]
		if !ok {
			entry = &aggregate{nemesis: Nemesis{
				UserID: meeting.OpponentID,
				Name:   meeting.OpponentName,
			}}
			byOpponent[meeting.OpponentID] = entry
		}
		entry.nemesis.Meetings++
		if !meeting.Won {
			entry.nemesis.Losses++
		}
	}
	candidates := make([]Nemesis, 0, len(byOpponent))
	for _, entry := range byOpponent {
		if entry.nemesis.Meetings >= 3 {
			candidates = append(candidates, entry.nemesis)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Losses != candidates[j].Losses {
			return candidates[i].Losses > candidates[j].Losses
		}
		if candidates[i].Meetings != candidates[j].Meetings {
			return candidates[i].Meetings > candidates[j].Meetings
		}
		if candidates[i].Name != candidates[j].Name {
			return candidates[i].Name < candidates[j].Name
		}
		return candidates[i].UserID.String() < candidates[j].UserID.String()
	})
	value := candidates[0]
	return &value
}

// Streak returns the player's current and longest weekly streak in their local
// Monday-Sunday calendar.
func (s *Service) Streak(ctx context.Context, userID uuid.UUID) (Streak, error) {
	if userID == uuid.Nil {
		return Streak{}, service.ErrUnauthenticated
	}
	timezone, location, err := s.userLocation(ctx, userID)
	if err != nil {
		return Streak{}, err
	}
	times, err := s.store.ListPlayerMatchTimes(ctx, userID)
	if err != nil {
		return Streak{}, err
	}
	now := s.now().In(location)
	currentWeek := startOfWeek(now)
	weeks := make(map[string]struct{})
	for _, at := range times {
		weeks[startOfWeek(at.In(location)).Format("2006-01-02")] = struct{}{}
	}
	_, currentHas := weeks[currentWeek.Format("2006-01-02")]
	current := 0
	cursor := currentWeek
	if !currentHas {
		cursor = currentWeek.AddDate(0, 0, -7)
	}
	for {
		if _, ok := weeks[cursor.Format("2006-01-02")]; !ok {
			break
		}
		current++
		cursor = cursor.AddDate(0, 0, -7)
	}
	atRisk := !currentHas && current > 0

	longest := 0
	run := 0
	var previous time.Time
	keys := make([]string, 0, len(weeks))
	for key := range weeks {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for index, key := range keys {
		parsed, err := time.ParseInLocation("2006-01-02", key, location)
		if err != nil {
			continue
		}
		if index > 0 && parsed.Equal(previous.AddDate(0, 0, 7)) {
			run++
		} else {
			run = 1
		}
		if run > longest {
			longest = run
		}
		previous = parsed
	}
	return Streak{
		Timezone:            timezone,
		WeekStart:           currentWeek.Format("2006-01-02"),
		CurrentStreak:       current,
		LongestStreak:       longest,
		CurrentWeekHasMatch: currentHas,
		AtRisk:              atRisk,
	}, nil
}

// Recap returns the in-app weekly recap for the player's local week. weekOf is
// an optional YYYY-MM-DD date inside the desired week.
func (s *Service) Recap(ctx context.Context, userID uuid.UUID, weekOf string) (Recap, error) {
	if userID == uuid.Nil {
		return Recap{}, service.ErrUnauthenticated
	}
	timezone, location, err := s.userLocation(ctx, userID)
	if err != nil {
		return Recap{}, err
	}
	now := s.now().In(location)
	reference := now
	if strings.TrimSpace(weekOf) != "" {
		parsed, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(weekOf), location)
		if err != nil {
			return Recap{}, fmt.Errorf("%w: week must be YYYY-MM-DD", service.ErrValidation)
		}
		reference = parsed
	}
	weekStartLocal := startOfWeek(reference)
	weekEndLocal := weekStartLocal.AddDate(0, 0, 7)
	startUTC := weekStartLocal.UTC()
	endUTC := weekEndLocal.UTC()

	recap := Recap{
		WeekStart:      weekStartLocal.Format("2006-01-02"),
		WeekEnd:        weekEndLocal.AddDate(0, 0, -1).Format("2006-01-02"),
		StartsAt:       startUTC,
		EndsAt:         endUTC,
		Timezone:       timezone,
		RatingDeltas:   make([]RatingDelta, 0),
		Achievements:   make([]AchievementUnlock, 0),
		NemesisChanges: make([]NemesisChange, 0),
	}

	playerMatches, err := s.store.ListPlayerMatchesBetween(ctx, userID, startUTC, endUTC)
	if err != nil {
		return Recap{}, err
	}
	recap.HasMatches = len(playerMatches) > 0
	recap.Matches = len(playerMatches)
	for _, match := range playerMatches {
		if sideWon(match.Side, match.Final) {
			recap.Wins++
		} else {
			recap.Losses++
		}
	}

	recap.XPEarned, err = s.store.SumXPEarnedBetween(ctx, userID, startUTC, endUTC)
	if err != nil {
		return Recap{}, err
	}
	if recap.XPEarned < 0 {
		recap.XPEarned = 0
	}
	recap.Achievements, err = s.store.ListAchievementsBetween(ctx, userID, startUTC, endUTC)
	if err != nil {
		return Recap{}, err
	}
	changes, err := s.store.ListPlayerMatchRatingChangesBetween(ctx, userID, startUTC, endUTC)
	if err != nil {
		return Recap{}, err
	}
	type deltaKey struct {
		groupID uuid.UUID
		sport   string
		format  string
	}
	type deltaAgg struct {
		delta   RatingDelta
		matches map[uuid.UUID]struct{}
	}
	aggs := make(map[deltaKey]*deltaAgg)
	changeByMatch := make(map[uuid.UUID]int)
	for _, change := range changes {
		changeByMatch[change.MatchID] = change.Delta
		key := deltaKey{groupID: change.GroupID, sport: change.Sport, format: change.Format}
		agg, ok := aggs[key]
		if !ok {
			agg = &deltaAgg{
				delta: RatingDelta{
					GroupID:   change.GroupID,
					GroupName: change.GroupName,
					Sport:     change.Sport,
					Format:    change.Format,
				},
				matches: make(map[uuid.UUID]struct{}),
			}
			aggs[key] = agg
		}
		if _, seen := agg.matches[change.MatchID]; !seen {
			agg.matches[change.MatchID] = struct{}{}
			agg.delta.Matches++
		}
		agg.delta.Delta += change.Delta
	}
	keys := make([]deltaKey, 0, len(aggs))
	for key := range aggs {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if aggs[keys[i]].delta.GroupName != aggs[keys[j]].delta.GroupName {
			return aggs[keys[i]].delta.GroupName < aggs[keys[j]].delta.GroupName
		}
		if keys[i].sport != keys[j].sport {
			return keys[i].sport < keys[j].sport
		}
		if keys[i].format != keys[j].format {
			return keys[i].format < keys[j].format
		}
		return keys[i].groupID.String() < keys[j].groupID.String()
	})
	for _, key := range keys {
		recap.RatingDeltas = append(recap.RatingDeltas, aggs[key].delta)
	}

	bestDelta := 0
	var bestWin *BestWin
	contexts := make(map[deltaKey]string)
	for _, match := range playerMatches {
		contextKey := deltaKey{groupID: match.GroupID, sport: match.Sport, format: match.Format}
		contexts[contextKey] = match.GroupName
		if match.Friendly || !sideWon(match.Side, match.Final) {
			continue
		}
		delta := changeByMatch[match.MatchID]
		if delta <= 0 || delta <= bestDelta {
			continue
		}
		bestDelta = delta
		opponents := append([]string(nil), match.OpponentNames...)
		bestWin = &BestWin{
			MatchID:     match.MatchID,
			GroupID:     match.GroupID,
			GroupName:   match.GroupName,
			Sport:       match.Sport,
			Format:      match.Format,
			RatingDelta: delta,
			Final:       match.Final,
			Opponents:   opponents,
			ValidAt:     match.ValidAt,
		}
	}
	recap.BestWin = bestWin

	if len(contexts) > 0 {
		allMeetings, err := s.store.ListOpponentMeetings(ctx, userID, nil, "", "")
		if err != nil {
			return Recap{}, err
		}
		contextKeys := make([]deltaKey, 0, len(contexts))
		for key := range contexts {
			contextKeys = append(contextKeys, key)
		}
		sort.Slice(contextKeys, func(i, j int) bool {
			if contexts[contextKeys[i]] != contexts[contextKeys[j]] {
				return contexts[contextKeys[i]] < contexts[contextKeys[j]]
			}
			if contextKeys[i].sport != contextKeys[j].sport {
				return contextKeys[i].sport < contextKeys[j].sport
			}
			if contextKeys[i].format != contextKeys[j].format {
				return contextKeys[i].format < contextKeys[j].format
			}
			return contextKeys[i].groupID.String() < contextKeys[j].groupID.String()
		})
		for _, key := range contextKeys {
			before := filterMeetings(allMeetings, key.groupID, key.sport, key.format, startUTC)
			after := filterMeetings(allMeetings, key.groupID, key.sport, key.format, endUTC)
			beforeNemesis := computeNemesis(before)
			afterNemesis := computeNemesis(after)
			if !nemesisChanged(beforeNemesis, afterNemesis) {
				continue
			}
			recap.NemesisChanges = append(recap.NemesisChanges, NemesisChange{
				GroupID:   key.groupID,
				GroupName: contexts[key],
				Sport:     key.sport,
				Format:    key.format,
				Before:    beforeNemesis,
				After:     afterNemesis,
			})
		}
	}
	return recap, nil
}

func nemesisChanged(before, after *Nemesis) bool {
	if before == nil && after == nil {
		return false
	}
	if before == nil || after == nil {
		return true
	}
	return before.UserID != after.UserID || before.Losses != after.Losses || before.Meetings != after.Meetings
}

func filterMeetings(meetings []OpponentMeeting, groupID uuid.UUID, sport, format string, before time.Time) []OpponentMeeting {
	filtered := make([]OpponentMeeting, 0)
	for _, meeting := range meetings {
		if meeting.GroupID != groupID || meeting.Sport != sport || meeting.Format != format {
			continue
		}
		if !meeting.ValidAt.Before(before) {
			continue
		}
		filtered = append(filtered, meeting)
	}
	return filtered
}

func (s *Service) userLocation(ctx context.Context, userID uuid.UUID) (string, *time.Location, error) {
	timezone, err := s.store.GetUserTimezone(ctx, userID)
	if err != nil {
		return "", nil, err
	}
	timezone = strings.TrimSpace(timezone)
	if timezone == "" {
		timezone = "UTC"
	}
	location, err := time.LoadLocation(timezone)
	if err != nil || location == nil {
		timezone = "UTC"
		location = time.UTC
	}
	return timezone, location, nil
}

func startOfWeek(t time.Time) time.Time {
	weekday := int(t.Weekday())
	offset := (weekday + 6) % 7
	year, month, day := t.Date()
	return time.Date(year, month, day-offset, 0, 0, 0, 0, t.Location())
}

func snapshotFromHistory(history []AccountMatch) CriteriaSnapshot {
	var snapshot CriteriaSnapshot
	currentStreak := 0
	for _, match := range history {
		snapshot.ValidMatches++
		if match.ConfirmedOpposing {
			snapshot.ExplicitConfirmations++
		}
		if match.Won {
			snapshot.Wins++
			currentStreak++
			if currentStreak > snapshot.LongestWinStreak {
				snapshot.LongestWinStreak = currentStreak
			}
		} else {
			currentStreak = 0
		}
	}
	return snapshot
}

// ProcessMatchValid awards match and win XP and evaluates achievements for
// every participant of a valid match.
func (s *Service) ProcessMatchValid(ctx context.Context, matchID uuid.UUID) error {
	match, err := s.store.GetMatchEngagementContext(ctx, matchID)
	if err != nil {
		return err
	}
	if match.State != "valid" {
		return nil
	}
	at := s.now().UTC()
	if match.ValidAt != nil {
		at = match.ValidAt.UTC()
	}
	winnerSide := ""
	if match.Final[0] > match.Final[1] {
		winnerSide = "A"
	} else if match.Final[1] > match.Final[0] {
		winnerSide = "B"
	}
	sourceKey := match.MatchID.String()
	for _, participant := range match.Participants {
		if _, err := s.store.AwardXP(ctx, participant.UserID, XPValidMatch, "valid_match", sourceKey, at); err != nil {
			return err
		}
		if winnerSide != "" && participant.Side == winnerSide {
			if _, err := s.store.AwardXP(ctx, participant.UserID, XPWin, "match_win", sourceKey, at); err != nil {
				return err
			}
		}
		if err := s.evaluateAchievements(ctx, participant.UserID); err != nil {
			return err
		}
	}
	return nil
}

// ProcessConfirmation awards explicit confirmation XP and re-evaluates
// achievements for the confirming opponent.
func (s *Service) ProcessConfirmation(ctx context.Context, matchID, userID uuid.UUID) error {
	match, err := s.store.GetMatchEngagementContext(ctx, matchID)
	if err != nil {
		return err
	}
	if match.State != "valid" || match.ConfirmedBy == nil || *match.ConfirmedBy != userID || match.SubmittedBy == nil {
		return nil
	}
	submitterSide := ""
	confirmerSide := ""
	for _, participant := range match.Participants {
		if participant.UserID == *match.SubmittedBy {
			submitterSide = participant.Side
		}
		if participant.UserID == userID {
			confirmerSide = participant.Side
		}
	}
	if submitterSide == "" || confirmerSide == "" || submitterSide == confirmerSide {
		return nil
	}
	at := s.now().UTC()
	if match.ValidAt != nil {
		at = match.ValidAt.UTC()
	}
	if _, err := s.store.AwardXP(ctx, userID, XPExplicitConfirmation, "explicit_confirmation",
		match.MatchID.String(), at); err != nil {
		return err
	}
	return s.evaluateAchievements(ctx, userID)
}

// Backfill awards missing historical XP and retroactively unlocks eligible
// achievements for all players.
func (s *Service) Backfill(ctx context.Context) error {
	matchIDs, err := s.store.ListValidMatchIDs(ctx)
	if err != nil {
		return err
	}
	for _, matchID := range matchIDs {
		if err := s.ProcessMatchValid(ctx, matchID); err != nil {
			return err
		}
	}
	confirmations, err := s.store.ListExplicitConfirmations(ctx)
	if err != nil {
		return err
	}
	for _, confirmation := range confirmations {
		if err := s.ProcessConfirmation(ctx, confirmation.MatchID, confirmation.UserID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) evaluateAchievements(ctx context.Context, userID uuid.UUID) error {
	entries, err := s.store.ListAchievements(ctx)
	if err != nil {
		return err
	}
	unlocked, err := s.store.ListUserAchievements(ctx, userID)
	if err != nil {
		return err
	}
	history, err := s.store.ListAccountMatches(ctx, userID)
	if err != nil {
		return err
	}
	times := make([]time.Time, 0, len(history))
	for _, match := range history {
		times = append(times, match.ValidAt)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	for i, at := range times {
		if i > 0 && at.Equal(times[i-1]) {
			continue
		}
		valid := make([]AccountMatch, 0, len(history))
		for _, match := range history {
			if !match.ValidAt.After(at) {
				valid = append(valid, match)
			}
		}
		snapshot := snapshotFromHistory(valid)
		for _, entry := range entries {
			if _, ok := unlocked[entry.Code]; ok {
				continue
			}
			if snapshot.ProgressFor(entry) < entry.Threshold {
				continue
			}
			if _, err := s.store.RecordAchievementUnlock(ctx, userID, entry.Code, at); err != nil {
				return err
			}
			unlocked[entry.Code] = at
		}
	}
	return nil
}

// ListNotifications returns recent in-app notifications with links and the
// user's total unread in-app count.
func (s *Service) ListNotifications(ctx context.Context, userID uuid.UUID, limit int) (NotificationList, error) {
	if userID == uuid.Nil {
		return NotificationList{}, service.ErrUnauthenticated
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	list, err := s.store.ListNotifications(ctx, userID, limit)
	if err != nil {
		return NotificationList{}, err
	}
	if list == nil {
		list = make([]Notification, 0)
	}
	for index := range list {
		list[index].Link = notificationLink(list[index])
	}
	unread, err := s.store.CountUnreadNotifications(ctx, userID)
	if err != nil {
		return NotificationList{}, err
	}
	return NotificationList{Notifications: list, UnreadCount: unread}, nil
}

func notificationLink(item Notification) string {
	switch item.Type {
	case "achievement_unlocked":
		return "/profile#achievements"
	}
	if item.MatchID != nil {
		return "/matches/" + item.MatchID.String()
	}
	return ""
}

// MarkNotificationRead marks a notification read.
func (s *Service) MarkNotificationRead(ctx context.Context, userID, notificationID uuid.UUID) error {
	if userID == uuid.Nil {
		return service.ErrUnauthenticated
	}
	if notificationID == uuid.Nil {
		return service.ErrNotFound
	}
	return s.store.MarkNotificationRead(ctx, userID, notificationID, s.now().UTC())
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
