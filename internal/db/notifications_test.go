package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/engagement"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/policy"
	"github.com/adrinand/tabclash-api/internal/store"
)

type discardBroker struct{}

func (discardBroker) SubscribeMatch(context.Context, matches.StreamMetadata) (<-chan matches.StreamUpdate, func(), error) {
	return nil, nil, nil
}
func (discardBroker) Publish(context.Context, matches.Snapshot) {}
func (discardBroker) CloseAll()                                 {}

func TestMatchInAppNotificationsIntegration(t *testing.T) {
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

	ownerID, adminID, memberID := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{ownerID, adminID, memberID} {
		execOK(t, pool, `INSERT INTO users (id, name) VALUES ($1, 'Player')`, id)
	}
	groupID := uuid.New()
	rawSettings, err := json.Marshal(groups.DefaultSettings())
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	execOK(t, pool, `
		INSERT INTO groups (id, created_by, name, settings)
		VALUES ($1, $2, 'Demo Group', $3::jsonb)
	`, groupID, ownerID, string(rawSettings))
	execOK(t, pool, `
		INSERT INTO memberships (user_id, group_id, role) VALUES
			($1, $4, 'owner'),
			($2, $4, 'admin'),
			($3, $4, 'member')
	`, ownerID, adminID, memberID, groupID)

	matchesService := matches.NewService(
		store.NewMatchesStore(pool),
		policy.NewPolicyService(),
		groups.NewRules(),
		discardBroker{},
		nil,
		matches.Timings{},
		nil,
	)
	engagementService := engagement.NewService(store.NewEngagementStore(pool))

	// listNotifications returns the exact notification map for one match and
	// verifies every row is a sent in-app row with minimal match_id data.
	listNotifications := func(matchID uuid.UUID) map[string][]uuid.UUID {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT user_id, type, channel, status, COALESCE(data->>'match_id', '')
			FROM notifications
			WHERE match_id = $1
			ORDER BY type, user_id
		`, matchID)
		if err != nil {
			t.Fatalf("query notifications: %v", err)
		}
		defer rows.Close()
		result := map[string][]uuid.UUID{}
		for rows.Next() {
			var (
				userID  uuid.UUID
				typ     string
				channel string
				status  string
				dataID  string
			)
			if err := rows.Scan(&userID, &typ, &channel, &status, &dataID); err != nil {
				t.Fatalf("scan notification: %v", err)
			}
			if channel != "in_app" || status != "sent" || dataID != matchID.String() {
				t.Fatalf("notification row = user %v type %q channel %q status %q data match %q", userID, typ, channel, status, dataID)
			}
			result[typ] = append(result[typ], userID)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate notifications: %v", err)
		}
		for typ := range result {
			sort.Slice(result[typ], func(i, j int) bool {
				return bytes.Compare(result[typ][i][:], result[typ][j][:]) < 0
			})
		}
		return result
	}
	expectNotifications := func(matchID uuid.UUID, want map[string][]uuid.UUID) {
		t.Helper()
		normalized := make(map[string][]uuid.UUID, len(want))
		for typ, users := range want {
			copied := append([]uuid.UUID(nil), users...)
			sort.Slice(copied, func(i, j int) bool {
				return bytes.Compare(copied[i][:], copied[j][:]) < 0
			})
			normalized[typ] = copied
		}
		got := listNotifications(matchID)
		if !reflect.DeepEqual(got, normalized) {
			t.Fatalf("notifications = %v, want %v", got, normalized)
		}
	}
	createMatch := func() matches.MatchDetail {
		t.Helper()
		detail, err := matchesService.CreateGroupMatch(ctx, ownerID, groupID, matches.CreateInput{
			Sport: matches.SportFoosball, Format: matches.FormatSingles,
		})
		if err != nil {
			t.Fatalf("CreateGroupMatch() error = %v", err)
		}
		if got := listNotifications(detail.ID); len(got) != 0 {
			t.Fatalf("match-created notifications = %v, want none", got)
		}
		return detail
	}
	join := func(matchID uuid.UUID) {
		t.Helper()
		if _, err := matchesService.Join(ctx, memberID, matchID, matches.SideB); err != nil {
			t.Fatalf("Join() error = %v", err)
		}
		execOK(t, pool, `UPDATE matches SET created_at = now() - interval '3 minutes' WHERE id = $1`, matchID)
		execOK(t, pool, `UPDATE match_participants SET accepted_at = now() - interval '3 minutes' WHERE match_id = $1`, matchID)
	}
	submit := func(matchID uuid.UUID) {
		t.Helper()
		if _, err := matchesService.SubmitResult(ctx, ownerID, matchID, matches.ResultInput{Final: []int{10, 7}}); err != nil {
			t.Fatalf("SubmitResult() error = %v", err)
		}
	}

	// Submission, explicit confirmation, idempotent retry, links, and unread
	// counts.
	basic := createMatch()
	join(basic.ID)
	submit(basic.ID)
	expectNotifications(basic.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
	})
	if _, err := matchesService.SubmitResult(ctx, ownerID, basic.ID, matches.ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(retry) error = %v", err)
	}
	expectNotifications(basic.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
	})
	memberList, err := engagementService.ListNotifications(ctx, memberID, 10)
	if err != nil || len(memberList.Notifications) != 1 || memberList.UnreadCount != 1 {
		t.Fatalf("member notifications = %+v, %v; want 1 unread", memberList, err)
	}
	if memberList.Notifications[0].Type != matches.NotificationResultSubmitted ||
		memberList.Notifications[0].Link != "/matches/"+basic.ID.String() {
		t.Errorf("member notification = %+v", memberList.Notifications[0])
	}
	if _, err := matchesService.Confirm(ctx, memberID, basic.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	expectNotifications(basic.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
		matches.NotificationResultConfirmed: {ownerID},
	})
	if _, err := matchesService.Confirm(ctx, memberID, basic.ID); err != nil {
		t.Fatalf("Confirm(retry) error = %v", err)
	}
	expectNotifications(basic.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
		matches.NotificationResultConfirmed: {ownerID},
	})
	ownerList, err := engagementService.ListNotifications(ctx, ownerID, 10)
	if err != nil || len(ownerList.Notifications) != 1 || ownerList.UnreadCount != 1 {
		t.Fatalf("owner notifications = %+v, %v; want 1 unread", ownerList, err)
	}
	if ownerList.Notifications[0].Type != matches.NotificationResultConfirmed ||
		ownerList.Notifications[0].Link != "/matches/"+basic.ID.String() {
		t.Errorf("owner notification = %+v", ownerList.Notifications[0])
	}
	if err := engagementService.MarkNotificationRead(ctx, ownerID, ownerList.Notifications[0].ID); err != nil {
		t.Fatalf("MarkNotificationRead() error = %v", err)
	}
	ownerList, err = engagementService.ListNotifications(ctx, ownerID, 10)
	if err != nil || ownerList.UnreadCount != 0 || ownerList.Notifications[0].ReadAt == nil {
		t.Fatalf("owner notifications after read = %+v, %v", ownerList, err)
	}

	// Disputes notify eligible verifiers only; resolution notifies participants.
	disputed := createMatch()
	join(disputed.ID)
	submit(disputed.ID)
	if _, err := matchesService.Dispute(ctx, memberID, disputed.ID, matches.DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	expectNotifications(disputed.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
		matches.NotificationMatchDisputed:   {adminID},
	})
	if _, err := matchesService.Dispute(ctx, memberID, disputed.ID, matches.DisputeInput{Reason: "retry"}); err != nil {
		t.Fatalf("Dispute(retry) error = %v", err)
	}
	expectNotifications(disputed.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
		matches.NotificationMatchDisputed:   {adminID},
	})
	if _, err := matchesService.Resolve(ctx, adminID, disputed.ID, matches.ResolveInput{Resolution: "valid"}); err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	expectNotifications(disputed.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
		matches.NotificationMatchDisputed:   {adminID},
		matches.NotificationResultConfirmed: {ownerID, memberID},
	})

	// Auto-validation notifies every participant and is idempotent.
	auto := createMatch()
	join(auto.ID)
	submit(auto.ID)
	if err := matchesService.AutoValidateMatch(ctx, auto.ID, time.Now().UTC()); err != nil {
		t.Fatalf("AutoValidateMatch() error = %v", err)
	}
	if err := matchesService.AutoValidateMatch(ctx, auto.ID, time.Now().UTC()); err != nil {
		t.Fatalf("AutoValidateMatch(retry) error = %v", err)
	}
	expectNotifications(auto.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
		matches.NotificationResultConfirmed: {ownerID, memberID},
	})

	// Admin void finalization notifies participants except the acting admin.
	voided := createMatch()
	join(voided.ID)
	submit(voided.ID)
	if _, err := matchesService.Edit(ctx, adminID, voided.ID, matches.EditInput{State: strPtr(matches.StateVoided)}); err != nil {
		t.Fatalf("Edit(voided) error = %v", err)
	}
	expectNotifications(voided.ID, map[string][]uuid.UUID{
		matches.NotificationResultSubmitted: {memberID},
		matches.NotificationResultVoided:    {ownerID, memberID},
	})

	// Reminders notify every participant once even if the job repeats.
	remind := createMatch()
	join(remind.ID)
	if err := matchesService.RemindOpenMatch(ctx, remind.ID, time.Now().UTC()); err != nil {
		t.Fatalf("RemindOpenMatch() error = %v", err)
	}
	if err := matchesService.RemindOpenMatch(ctx, remind.ID, time.Now().UTC()); err != nil {
		t.Fatalf("RemindOpenMatch(retry) error = %v", err)
	}
	expectNotifications(remind.ID, map[string][]uuid.UUID{
		matches.NotificationMatchReminder: {ownerID, memberID},
	})

	// Personal notification history and unread count survive leaving the
	// group; only the match link stops resolving via membership checks.
	execOK(t, pool, `DELETE FROM memberships WHERE group_id = $1 AND user_id = $2`, groupID, memberID)
	memberHistory, err := engagementService.ListNotifications(ctx, memberID, 100)
	if err != nil || len(memberHistory.Notifications) == 0 || memberHistory.UnreadCount != len(memberHistory.Notifications) {
		t.Fatalf("member history after leaving group = %+v, %v", memberHistory, err)
	}
	for _, notification := range memberHistory.Notifications {
		if notification.MatchID == nil || notification.Link != "/matches/"+notification.MatchID.String() {
			t.Fatalf("member history notification = %+v, want relative match link", notification)
		}
	}
	if _, err := matchesService.Get(ctx, memberID, basic.ID); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("Get() after leaving group error = %v, want ErrNotFound", err)
	}

	// No Slack rows or non-minimal payloads were written.
	var slackCount, nonMinimalCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE channel <> 'in_app'`).Scan(&slackCount); err != nil {
		t.Fatalf("count non-in-app notifications: %v", err)
	}
	if slackCount != 0 {
		t.Errorf("non-in-app notification rows = %d, want 0", slackCount)
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM notifications
		WHERE data <> jsonb_build_object('match_id', match_id::text)
	`).Scan(&nonMinimalCount); err != nil {
		t.Fatalf("count non-minimal notification payloads: %v", err)
	}
	if nonMinimalCount != 0 {
		t.Errorf("non-minimal notification payload rows = %d, want 0", nonMinimalCount)
	}
}
