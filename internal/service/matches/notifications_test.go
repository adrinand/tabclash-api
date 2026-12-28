package matches

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service/policy"
)

func assertNotificationRecord(t *testing.T, f *fakeStore, index int, matchID uuid.UUID, wantType string, wantRecipients ...uuid.UUID) {
	t.Helper()
	if index < 0 || index >= len(f.notifications) {
		t.Fatalf("notification record %d missing; records = %+v", index, f.notifications)
	}
	record := f.notifications[index]
	sort.Slice(wantRecipients, func(i, j int) bool {
		return bytesCompareUUID(wantRecipients[i], wantRecipients[j]) < 0
	})
	if record.MatchID != matchID || record.Type != wantType || len(record.Recipients) != len(wantRecipients) {
		t.Fatalf("notification record = %+v, want match=%v type=%q recipients=%v", record, matchID, wantType, wantRecipients)
	}
	for i := range wantRecipients {
		if record.Recipients[i] != wantRecipients[i] {
			t.Fatalf("notification recipients = %v, want %v", record.Recipients, wantRecipients)
		}
	}
}

func TestSubmissionAndConfirmationNotifications(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if len(f.store.notifications) != 0 {
		t.Fatalf("create notifications = %+v, want none", f.store.notifications)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	if len(f.store.notifications) != 0 {
		t.Fatalf("join notifications = %+v, want none", f.store.notifications)
	}
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	if len(f.store.notifications) != 1 {
		t.Fatalf("submit notifications = %+v, want 1", f.store.notifications)
	}
	assertNotificationRecord(t, f.store, 0, detail.ID, NotificationResultSubmitted, f.member)

	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(retry) error = %v", err)
	}
	if len(f.store.notifications) != 1 {
		t.Fatalf("retry submit notifications = %+v, want no duplicate", f.store.notifications)
	}

	if _, err := f.svc.Confirm(ctx, f.owner, detail.ID); err == nil {
		t.Fatal("Confirm(submitter) error = nil, want ErrForbidden")
	}
	if len(f.store.notifications) != 1 {
		t.Fatalf("denied confirm notifications = %+v, want no new record", f.store.notifications)
	}
	if _, err := f.svc.Confirm(ctx, f.member, detail.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if len(f.store.notifications) != 2 {
		t.Fatalf("confirm notifications = %+v, want 2", f.store.notifications)
	}
	assertNotificationRecord(t, f.store, 1, detail.ID, NotificationResultConfirmed, f.owner)
	if _, err := f.svc.Confirm(ctx, f.member, detail.ID); err != nil {
		t.Fatalf("Confirm(retry) error = %v", err)
	}
	if len(f.store.notifications) != 2 {
		t.Fatalf("retry confirm notifications = %+v, want no duplicate", f.store.notifications)
	}
}

func TestAutoValidationNotificationsAllParticipants(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	detail := f.fullMatch(t, SportFoosball, false)
	before := len(f.store.notifications)
	if err := f.svc.AutoValidateMatch(ctx, detail.ID, f.clock); err != nil {
		t.Fatalf("AutoValidateMatch() error = %v", err)
	}
	if len(f.store.notifications) != before+1 {
		t.Fatalf("auto-valid notifications = %+v, want one new record", f.store.notifications)
	}
	assertNotificationRecord(t, f.store, before, detail.ID, NotificationResultConfirmed, f.owner, f.member)
	if err := f.svc.AutoValidateMatch(ctx, detail.ID, f.clock); err != nil {
		t.Fatalf("AutoValidateMatch(retry) error = %v", err)
	}
	if len(f.store.notifications) != before+1 {
		t.Fatalf("retry auto-valid notifications = %+v, want no duplicate", f.store.notifications)
	}
}

func TestDisputeNotificationsFollowConflictPolicy(t *testing.T) {
	t.Run("non-participating manager receives dispute and participants receive resolution", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		detail := f.fullMatch(t, SportFoosball, false)
		before := len(f.store.notifications)
		if _, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: "wrong"}); err != nil {
			t.Fatalf("Dispute() error = %v", err)
		}
		if len(f.store.notifications) != before+1 {
			t.Fatalf("dispute notifications = %+v, want one new record", f.store.notifications)
		}
		assertNotificationRecord(t, f.store, before, detail.ID, NotificationMatchDisputed, f.admin)
		if _, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: "retry"}); err != nil {
			t.Fatalf("Dispute(retry) error = %v", err)
		}
		if len(f.store.notifications) != before+1 {
			t.Fatalf("retry dispute notifications = %+v, want no duplicate", f.store.notifications)
		}
		if _, err := f.svc.Resolve(ctx, f.admin, detail.ID, ResolveInput{Resolution: "voided"}); err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(f.store.notifications) != before+2 {
			t.Fatalf("resolve notifications = %+v, want one new record", f.store.notifications)
		}
		assertNotificationRecord(t, f.store, before+1, detail.ID, NotificationResultVoided, f.owner, f.member)
	})

	t.Run("doubles notifies all opposing-side participants", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		f.store.memberships[f.group][f.extra] = policy.Membership{UserID: f.extra, GroupID: f.group, Role: policy.RoleMember}
		detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatDoubles})
		if err != nil {
			t.Fatalf("CreateGroupMatch() error = %v", err)
		}
		for _, join := range []struct {
			user uuid.UUID
			side string
		}{
			{f.admin, SideA}, {f.member, SideB}, {f.extra, SideB},
		} {
			f.clock = f.clock.Add(time.Second)
			if _, err := f.svc.Join(ctx, join.user, detail.ID, join.side); err != nil {
				t.Fatalf("Join() error = %v", err)
			}
		}
		f.clock = f.clock.Add(MinFoosballDuration)
		if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
			t.Fatalf("SubmitResult() error = %v", err)
		}
		if len(f.store.notifications) != 1 {
			t.Fatalf("submit notifications = %+v, want 1", f.store.notifications)
		}
		assertNotificationRecord(t, f.store, 0, detail.ID, NotificationResultSubmitted, f.member, f.extra)

		before := len(f.store.notifications)
		if _, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: "wrong"}); err != nil {
			t.Fatalf("Dispute() error = %v", err)
		}
		// Both managers played, so only the owner is eligible; the admin is
		// excluded by the conflict-of-interest rule.
		if len(f.store.notifications) != before+1 {
			t.Fatalf("dispute notifications = %+v, want one new record", f.store.notifications)
		}
		assertNotificationRecord(t, f.store, before, detail.ID, NotificationMatchDisputed, f.owner)
	})

	t.Run("dispute opener is excluded even when eligible", func(t *testing.T) {
		f := newFixture(t)
		ctx := context.Background()
		detail, err := f.svc.CreateGroupMatch(ctx, f.admin, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
		if err != nil {
			t.Fatalf("CreateGroupMatch() error = %v", err)
		}
		if _, err := f.svc.Join(ctx, f.owner, detail.ID, SideB); err != nil {
			t.Fatalf("Join() error = %v", err)
		}
		f.clock = f.clock.Add(MinFoosballDuration)
		if _, err := f.svc.SubmitResult(ctx, f.admin, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
			t.Fatalf("SubmitResult() error = %v", err)
		}
		before := len(f.store.notifications)
		if _, err := f.svc.Dispute(ctx, f.owner, detail.ID, DisputeInput{Reason: "wrong"}); err != nil {
			t.Fatalf("Dispute() error = %v", err)
		}
		if len(f.store.notifications) != before {
			t.Fatalf("dispute notifications = %+v, want none (opener excluded)", f.store.notifications)
		}
	})
}

func TestEditNotificationsOnlyWhenFinalized(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	detail := f.fullMatch(t, SportFoosball, false)
	before := len(f.store.notifications)
	if _, err := f.svc.Edit(ctx, f.admin, detail.ID, EditInput{Score: &ResultInput{Final: []int{7, 10}}}); err != nil {
		t.Fatalf("Edit(pending score) error = %v", err)
	}
	if len(f.store.notifications) != before {
		t.Fatalf("pending score edit notifications = %+v, want none", f.store.notifications)
	}
	if _, err := f.svc.Edit(ctx, f.admin, detail.ID, EditInput{State: strPtr(StateValid)}); err != nil {
		t.Fatalf("Edit(valid) error = %v", err)
	}
	if len(f.store.notifications) != before+1 {
		t.Fatalf("edit valid notifications = %+v, want one new record", f.store.notifications)
	}
	assertNotificationRecord(t, f.store, before, detail.ID, NotificationResultConfirmed, f.owner, f.member)

	voided := f.fullMatch(t, SportTableTennis, false)
	before = len(f.store.notifications)
	if _, err := f.svc.Edit(ctx, f.admin, voided.ID, EditInput{State: strPtr(StateVoided)}); err != nil {
		t.Fatalf("Edit(voided) error = %v", err)
	}
	if len(f.store.notifications) != before+1 {
		t.Fatalf("edit voided notifications = %+v, want one new record", f.store.notifications)
	}
	assertNotificationRecord(t, f.store, before, voided.ID, NotificationResultVoided, f.owner, f.member)
}

func TestReminderNotificationsAllParticipants(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	if err := f.svc.RemindOpenMatch(ctx, detail.ID, f.clock); err != nil {
		t.Fatalf("RemindOpenMatch() error = %v", err)
	}
	if len(f.store.notifications) != 1 {
		t.Fatalf("reminder notifications = %+v, want 1", f.store.notifications)
	}
	assertNotificationRecord(t, f.store, 0, detail.ID, NotificationMatchReminder, f.owner, f.member)
}
