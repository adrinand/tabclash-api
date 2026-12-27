package matches

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

func TestCreateFriendlyMatch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	detail, err := f.svc.CreateGroupMatch(ctx, f.member, f.group, CreateInput{
		Sport: SportFoosball, Format: FormatSingles, Friendly: true,
	})
	if err != nil {
		t.Fatalf("CreateGroupMatch(friendly) error = %v", err)
	}
	if !detail.Friendly {
		t.Error("Friendly = false, want true")
	}
	if len(detail.Events) != 1 || string(detail.Events[0].Data) != `{"friendly":true}` {
		t.Errorf("events = %+v, want friendly event data", detail.Events)
	}
	if got := f.store.matches[detail.ID].Friendly; !got {
		t.Error("stored match Friendly = false, want true")
	}
}

func TestMinimumDurationBlocksResultSubmission(t *testing.T) {
	tests := []struct {
		name     string
		sport    string
		wait     time.Duration
		final    []int
		tooShort time.Duration
	}{
		{name: "foosball", sport: SportFoosball, tooShort: 59 * time.Second, wait: 60 * time.Second, final: []int{10, 7}},
		{name: "table tennis", sport: SportTableTennis, tooShort: 119 * time.Second, wait: 120 * time.Second, final: []int{11, 9}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: tt.sport, Format: FormatSingles})
			if err != nil {
				t.Fatalf("create error = %v", err)
			}
			f.clock = f.clock.Add(time.Minute)
			if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
				t.Fatalf("join error = %v", err)
			}
			// The latest lobby join is the baseline, not creation time.
			f.clock = f.clock.Add(tt.tooShort)
			if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: tt.final}); !errors.Is(err, service.ErrMatchTooShort) {
				t.Fatalf("SubmitResult(too short) error = %v, want ErrMatchTooShort", err)
			}
			if got := f.store.matches[detail.ID].State; got != StateOpen {
				t.Fatalf("state after rejected submission = %q, want open", got)
			}
			f.clock = f.clock.Add(tt.wait - tt.tooShort)
			if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: tt.final}); err != nil {
				t.Fatalf("SubmitResult(at minimum) error = %v", err)
			}
		})
	}
}

func TestMinimumDurationAppliesToFriendlyMatches(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{
		Sport: SportFoosball, Format: FormatSingles, Friendly: true,
	})
	if err != nil {
		t.Fatalf("create error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("join error = %v", err)
	}
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrMatchTooShort) {
		t.Fatalf("SubmitResult(friendly too short) error = %v, want ErrMatchTooShort", err)
	}
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(friendly) error = %v", err)
	}
}

func (f *fixture) fullMatch(t *testing.T, sport string, friendly bool) MatchDetail {
	t.Helper()
	ctx := context.Background()
	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{
		Sport: sport, Format: FormatSingles, Friendly: friendly,
	})
	if err != nil {
		t.Fatalf("create error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("join error = %v", err)
	}
	f.clock = f.clock.Add(MinFoosballDuration)
	final := []int{10, 7}
	if sport == SportTableTennis {
		f.clock = f.clock.Add(MinTableTennisDuration - MinFoosballDuration)
		final = []int{11, 7}
	}
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: final}); err != nil {
		t.Fatalf("submit error = %v", err)
	}
	return detail
}

func TestConfirmResult(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	detail := f.fullMatch(t, SportFoosball, false)

	if _, err := f.svc.Confirm(ctx, f.owner, detail.ID); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("Submitter confirm error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Confirm(ctx, f.out, detail.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Outsider confirm error = %v, want ErrNotFound", err)
	}
	response, err := f.svc.Confirm(ctx, f.member, detail.ID)
	if err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if response.Match.ID != detail.ID || response.Match.State != StateValid {
		t.Errorf("response = %+v", response)
	}
	stored := f.store.matches[detail.ID]
	if stored.State != StateValid || stored.ConfirmedBy == nil || *stored.ConfirmedBy != f.member || stored.ConfirmedAt == nil {
		t.Errorf("stored = %+v", stored)
	}
	// Idempotent retry by the same confirmer.
	if _, err := f.svc.Confirm(ctx, f.member, detail.ID); err != nil {
		t.Errorf("Confirm(retry) error = %v", err)
	}
	foundConfirmation, foundRating := false, false
	for _, job := range f.store.jobs {
		if job == "engagement_confirmation" {
			foundConfirmation = true
		}
		if job == "rating_apply" {
			foundRating = true
		}
	}
	if !foundConfirmation || !foundRating {
		t.Errorf("jobs = %v, want engagement confirmation and rating_apply", f.store.jobs)
	}
	// Agreed matches are immutable.
	if _, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: "late"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Dispute(agreed) error = %v, want ErrConflict", err)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, detail.ID, ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(agreed) error = %v, want ErrConflict", err)
	}
	if _, err := f.svc.Edit(ctx, f.admin, detail.ID, EditInput{State: strPtr(StateVoided)}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Edit(agreed) error = %v, want ErrConflict", err)
	}

	friendly := f.fullMatch(t, SportFoosball, true)
	before := len(f.store.jobs)
	if _, err := f.svc.Confirm(ctx, f.member, friendly.ID); err != nil {
		t.Fatalf("Confirm(friendly) error = %v", err)
	}
	for _, job := range f.store.jobs[before:] {
		if job == "rating_apply" {
			t.Errorf("friendly confirmation enqueued rating_apply: %v", f.store.jobs[before:])
		}
	}
}

func TestDisputeMovesPendingMatchToDisputed(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	detail := f.fullMatch(t, SportFoosball, false)

	if _, err := f.svc.Dispute(ctx, f.owner, detail.ID, DisputeInput{Reason: "not allowed"}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("Submitter dispute error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Dispute(ctx, f.out, detail.ID, DisputeInput{Reason: "not allowed"}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Outsider dispute error = %v, want ErrNotFound", err)
	}
	response, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: "  score was 9-7  "})
	if err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	if response.Match.State != StateDisputed || response.Dispute.Status != DisputeStatusOpen || response.Dispute.Reason != "score was 9-7" {
		t.Errorf("response = %+v", response)
	}
	if got := f.store.matches[detail.ID].State; got != StateDisputed {
		t.Errorf("match state after dispute = %q, want disputed", got)
	}
	if len(f.store.jobs) != 0 {
		t.Errorf("dispute enqueued jobs = %v, want none", f.store.jobs)
	}
	// Same opener retry is idempotent.
	retry, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: "again"})
	if err != nil || retry.Dispute.ID != response.Dispute.ID || retry.Match.State != StateDisputed {
		t.Errorf("Dispute(retry) = %+v, %v; want same dispute", retry, err)
	}
	// Policy denials remain hidden on an already-disputed match.
	if _, err := f.svc.Dispute(ctx, f.owner, detail.ID, DisputeInput{Reason: "submitter"}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("Dispute(disputed submitter) error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Dispute(ctx, f.out, detail.ID, DisputeInput{Reason: "outsider"}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Dispute(disputed outsider) error = %v, want ErrNotFound", err)
	}
	got, err := f.svc.Get(ctx, f.owner, detail.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if !got.HasOpenDispute || got.OpenDispute == nil || got.OpenDispute.ID != response.Dispute.ID {
		t.Errorf("detail dispute = %+v, want open dispute", got.OpenDispute)
	}
	if _, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: string(make([]byte, 501))}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("long reason error = %v, want ErrValidation", err)
	}
}

func TestResolveAndEditOnlyUnsettledMatches(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.svc.Resolve(ctx, f.admin, f.fullMatch(t, SportFoosball, false).ID, ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(pending) error = %v, want ErrConflict", err)
	}

	// Resolve a disputed result as valid: agreed/final with rating_apply.
	validDetail := f.fullMatch(t, SportFoosball, false)
	if _, err := f.svc.Dispute(ctx, f.member, validDetail.ID, DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute(valid flow) error = %v", err)
	}
	if _, err := f.svc.Resolve(ctx, f.member, validDetail.ID, ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member resolve error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Resolve(ctx, f.out, validDetail.ID, ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("outsider resolve error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, validDetail.ID, ResolveInput{Resolution: "bogus"}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid resolution error = %v, want ErrValidation", err)
	}
	beforeJobs := len(f.store.jobs)
	response, err := f.svc.Resolve(ctx, f.admin, validDetail.ID, ResolveInput{Resolution: "valid"})
	if err != nil || response.Match.State != StateValid {
		t.Fatalf("Resolve(valid) = %+v, %v", response, err)
	}
	if got := f.store.matches[validDetail.ID].State; got != StateValid {
		t.Errorf("stored state = %q, want valid", got)
	}
	jobs := f.store.jobs[beforeJobs:]
	if len(jobs) != 2 || jobs[0] != "rating_apply" || jobs[1] != "engagement_match_valid" {
		t.Errorf("jobs after resolve valid = %v", jobs)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, validDetail.ID, ResolveInput{Resolution: "voided"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(agreed) error = %v, want ErrConflict", err)
	}
	if _, err := f.svc.Edit(ctx, f.admin, validDetail.ID, EditInput{State: strPtr(StateVoided)}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Edit(agreed) error = %v, want ErrConflict", err)
	}

	// Resolve a disputed result as voided: terminal with no rating job.
	voidDetail := f.fullMatch(t, SportFoosball, false)
	if _, err := f.svc.Dispute(ctx, f.member, voidDetail.ID, DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute(void flow) error = %v", err)
	}
	beforeJobs = len(f.store.jobs)
	response, err = f.svc.Resolve(ctx, f.admin, voidDetail.ID, ResolveInput{Resolution: "voided"})
	if err != nil || response.Match.State != StateVoided {
		t.Fatalf("Resolve(voided) = %+v, %v", response, err)
	}
	if got := f.store.jobs[beforeJobs:]; len(got) != 0 {
		t.Errorf("jobs after resolve voided = %v, want none", got)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, voidDetail.ID, ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(voided) error = %v, want ErrConflict", err)
	}
	if _, err := f.svc.Edit(ctx, f.admin, voidDetail.ID, EditInput{Score: &ResultInput{Final: []int{10, 7}}}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Edit(voided) error = %v, want ErrConflict", err)
	}

	// Admin can correct a pending score and then finalize it, but cannot touch
	// a finalized match afterward.
	editDetail := f.fullMatch(t, SportFoosball, false)
	jobsBeforeEdit := len(f.store.jobs)
	if _, err := f.svc.Edit(ctx, f.member, editDetail.ID, EditInput{State: strPtr(StateValid)}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member edit error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Edit(ctx, f.admin, editDetail.ID, EditInput{}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("empty edit error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.Edit(ctx, f.admin, editDetail.ID, EditInput{State: strPtr("disputed")}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid edit state error = %v, want ErrValidation", err)
	}
	edited, err := f.svc.Edit(ctx, f.admin, editDetail.ID, EditInput{Score: &ResultInput{Final: []int{7, 10}}})
	if err != nil || edited.State != StatePending || edited.Score == nil || edited.Score.Final[0] != 7 {
		t.Fatalf("Edit(pending score) = %+v, %v", edited, err)
	}
	if got := f.store.jobs[jobsBeforeEdit:]; len(got) != 0 {
		t.Errorf("pending score edit jobs = %v, want none", got)
	}
	edited, err = f.svc.Edit(ctx, f.admin, editDetail.ID, EditInput{State: strPtr(StateValid)})
	if err != nil || edited.State != StateValid || edited.Score == nil || edited.Score.Final[1] != 10 {
		t.Fatalf("Edit(finalize valid) = %+v, %v", edited, err)
	}
	if got := f.store.jobs[jobsBeforeEdit:]; len(got) != 2 || got[0] != "rating_apply" || got[1] != "engagement_match_valid" {
		t.Errorf("jobs after edit valid = %v", got)
	}
	if _, err := f.svc.Edit(ctx, f.admin, editDetail.ID, EditInput{State: strPtr(StateVoided)}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Edit(agreed) error = %v, want ErrConflict", err)
	}
}

func TestAdminCanVoidPendingAndDisputedMatch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	pending := f.fullMatch(t, SportFoosball, false)
	edited, err := f.svc.Edit(ctx, f.admin, pending.ID, EditInput{State: strPtr(StateVoided)})
	if err != nil || edited.State != StateVoided {
		t.Fatalf("Edit(pending void) = %+v, %v", edited, err)
	}
	if len(f.store.jobs) != 0 {
		t.Errorf("pending void jobs = %v, want none", f.store.jobs)
	}

	disputed := f.fullMatch(t, SportTableTennis, false)
	if _, err := f.svc.Dispute(ctx, f.member, disputed.ID, DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	edited, err = f.svc.Edit(ctx, f.admin, disputed.ID, EditInput{Score: &ResultInput{Final: []int{11, 5}}, State: strPtr(StateValid)})
	if err != nil || edited.State != StateValid || edited.Score == nil || edited.Score.Final[0] != 11 {
		t.Fatalf("Edit(disputed valid) = %+v, %v", edited, err)
	}
	if got := f.store.jobs; len(got) != 2 || got[0] != "rating_apply" || got[1] != "engagement_match_valid" {
		t.Errorf("jobs after edit disputed valid = %v", got)
	}
}

type fakeHeadToHead struct {
	calls int
	actor uuid.UUID
	match uuid.UUID
}

func (p *fakeHeadToHead) MatchHeadToHead(_ context.Context, actorID, matchID uuid.UUID) (*HeadToHeadSnippet, error) {
	p.calls++
	p.actor, p.match = actorID, matchID
	return &HeadToHeadSnippet{
		GroupID: uuid.New(),
		Sport:   SportFoosball,
		Format:  FormatSingles,
		Opponents: []RivalryOpponent{
			{UserID: uuid.New(), Name: "Rival", Meetings: 3, Wins: 2, Losses: 1},
		},
	}, nil
}

func TestMatchDetailHeadToHeadOnlyForParticipants(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	provider := &fakeHeadToHead{}
	f.svc = NewService(f.store, f.svc.policy, f.svc.groupRules, newTestBroker(), f.sessions, Timings{}, provider)
	f.svc.now = func() time.Time { return f.clock }

	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("create error = %v", err)
	}
	participantView, err := f.svc.Get(ctx, f.owner, detail.ID)
	if err != nil {
		t.Fatalf("Get(participant) error = %v", err)
	}
	if participantView.HeadToHead == nil || len(participantView.HeadToHead.Opponents) != 1 {
		t.Errorf("participant head_to_head = %+v", participantView.HeadToHead)
	}
	if provider.calls != 2 || provider.actor != f.owner || provider.match != detail.ID {
		t.Errorf("provider call = calls %d actor %v match %v", provider.calls, provider.actor, provider.match)
	}
	memberView, err := f.svc.Get(ctx, f.member, detail.ID)
	if err != nil {
		t.Fatalf("Get(non-participant member) error = %v", err)
	}
	if memberView.HeadToHead != nil {
		t.Errorf("non-participant head_to_head = %+v, want nil", memberView.HeadToHead)
	}
	if provider.calls != 2 {
		t.Errorf("provider calls after non-participant = %d, want 2", provider.calls)
	}
}

func strPtr(value string) *string { return &value }

func TestResolveAndEditEnforceConflictOfInterest(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.store.memberships[f.group][f.extra] = policy.Membership{UserID: f.extra, GroupID: f.group, Role: policy.RoleMember}

	// Owner and member play; admin is the non-participating manager.
	pending := f.fullMatch(t, SportFoosball, false)
	if _, err := f.svc.Edit(ctx, f.owner, pending.ID, EditInput{Score: &ResultInput{Final: []int{8, 10}}}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("participating owner edit error = %v, want ErrForbidden", err)
	}
	edited, err := f.svc.Edit(ctx, f.admin, pending.ID, EditInput{Score: &ResultInput{Final: []int{8, 10}}})
	if err != nil {
		t.Fatalf("non-participating admin edit error = %v", err)
	}
	if !edited.CanResolve || !edited.CanEdit {
		t.Errorf("admin detail flags = resolve %t edit %t, want both true", edited.CanResolve, edited.CanEdit)
	}
	if _, err := f.svc.Dispute(ctx, f.member, pending.ID, DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	if _, err := f.svc.Resolve(ctx, f.owner, pending.ID, ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("participating owner resolve error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Edit(ctx, f.owner, pending.ID, EditInput{State: strPtr(StateVoided)}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("participating owner finalize error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, pending.ID, ResolveInput{Resolution: "valid"}); err != nil {
		t.Fatalf("non-participating admin resolve error = %v", err)
	}

	ownerView, err := f.svc.Get(ctx, f.owner, pending.ID)
	if err != nil {
		t.Fatalf("Get(owner) error = %v", err)
	}
	if ownerView.CanResolve || ownerView.CanEdit {
		t.Errorf("owner detail flags = resolve %t edit %t, want both false", ownerView.CanResolve, ownerView.CanEdit)
	}
	adminView, err := f.svc.Get(ctx, f.admin, pending.ID)
	if err != nil {
		t.Fatalf("Get(admin) error = %v", err)
	}
	if !adminView.CanResolve || !adminView.CanEdit {
		t.Errorf("admin detail flags = resolve %t edit %t, want both true", adminView.CanResolve, adminView.CanEdit)
	}
	memberView, err := f.svc.Get(ctx, f.member, pending.ID)
	if err != nil {
		t.Fatalf("Get(member) error = %v", err)
	}
	if memberView.CanResolve || memberView.CanEdit {
		t.Errorf("member detail flags = resolve %t edit %t, want both false", memberView.CanResolve, memberView.CanEdit)
	}

	// Doubles where every manager (owner and admin) plays: owner may act, admin may not.
	doubles, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatDoubles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(doubles) error = %v", err)
	}
	for index, join := range []struct {
		user uuid.UUID
		side string
	}{
		{f.admin, SideA},
		{f.member, SideB},
		{f.extra, SideB},
	} {
		f.clock = f.clock.Add(time.Second)
		if _, err := f.svc.Join(ctx, join.user, doubles.ID, join.side); err != nil {
			t.Fatalf("Join(doubles %d) error = %v", index, err)
		}
	}
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, doubles.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(doubles) error = %v", err)
	}
	if _, err := f.svc.Edit(ctx, f.admin, doubles.ID, EditInput{Score: &ResultInput{Final: []int{7, 10}}}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("participating admin edit error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Edit(ctx, f.owner, doubles.ID, EditInput{Score: &ResultInput{Final: []int{8, 10}}}); err != nil {
		t.Fatalf("owner edit when all managers played error = %v", err)
	}
	if _, err := f.svc.Dispute(ctx, f.member, doubles.ID, DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute(doubles) error = %v", err)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, doubles.ID, ResolveInput{Resolution: "voided"}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("participating admin resolve error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Resolve(ctx, f.owner, doubles.ID, ResolveInput{Resolution: "voided"}); err != nil {
		t.Fatalf("owner resolve when all managers played error = %v", err)
	}
}
