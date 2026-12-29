package matches

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

type fakeStore struct {
	groups        map[uuid.UUID]GroupContext
	memberships   map[uuid.UUID]map[uuid.UUID]policy.Membership
	matches       map[uuid.UUID]Match
	participants  map[uuid.UUID][]Participant
	events        map[uuid.UUID][]Event
	disputes      map[uuid.UUID][]Dispute
	names         map[uuid.UUID]string
	jobs          []string
	reminders     []uuid.UUID
	notifications []recordedNotification
	listEventsErr error
}

type recordedNotification struct {
	MatchID    uuid.UUID
	Type       string
	Recipients []uuid.UUID
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		groups:       map[uuid.UUID]GroupContext{},
		memberships:  map[uuid.UUID]map[uuid.UUID]policy.Membership{},
		matches:      map[uuid.UUID]Match{},
		participants: map[uuid.UUID][]Participant{},
		events:       map[uuid.UUID][]Event{},
		disputes:     map[uuid.UUID][]Dispute{},
		names:        map[uuid.UUID]string{},
	}
}

func (f *fakeStore) recordNotification(matchID uuid.UUID, notificationType string, recipients []uuid.UUID) {
	if len(recipients) == 0 {
		return
	}
	copied := append([]uuid.UUID(nil), recipients...)
	sort.Slice(copied, func(i, j int) bool {
		return bytes.Compare(copied[i][:], copied[j][:]) < 0
	})
	f.notifications = append(f.notifications, recordedNotification{
		MatchID: matchID, Type: notificationType, Recipients: copied,
	})
}

func (f *fakeStore) GetGroupContext(_ context.Context, groupID uuid.UUID) (GroupContext, error) {
	group, ok := f.groups[groupID]
	if !ok {
		return GroupContext{}, service.ErrNotFound
	}
	return group, nil
}

func (f *fakeStore) GetMembership(_ context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error) {
	members, ok := f.memberships[groupID]
	if !ok {
		return policy.Membership{}, false, nil
	}
	membership, ok := members[userID]
	return membership, ok, nil
}

func (f *fakeStore) ListGroupManagers(_ context.Context, groupID uuid.UUID) ([]policy.Manager, error) {
	members := f.memberships[groupID]
	managers := make([]policy.Manager, 0, len(members))
	for _, membership := range members {
		if membership.GroupID != groupID {
			continue
		}
		if membership.Role != policy.RoleOwner && membership.Role != policy.RoleAdmin {
			continue
		}
		managers = append(managers, policy.Manager{UserID: membership.UserID, Role: membership.Role})
	}
	sort.Slice(managers, func(i, j int) bool {
		if managers[i].Role != managers[j].Role {
			return managers[i].Role == policy.RoleOwner
		}
		return bytes.Compare(managers[i].UserID[:], managers[j].UserID[:]) < 0
	})
	return managers, nil
}

func (f *fakeStore) CreateMatch(_ context.Context, match Match, creator Participant, event Event) error {
	if _, exists := f.matches[match.ID]; exists {
		return service.ErrConflict
	}
	if match.Revision == 0 {
		match.Revision = 1
	}
	f.matches[match.ID] = match
	creator.Name = f.names[creator.UserID]
	creator.GroupMemberAtPlay = match.GroupID != uuid.Nil
	f.participants[match.ID] = []Participant{creator}
	f.events[match.ID] = []Event{event}
	return nil
}

func (f *fakeStore) GetMatch(_ context.Context, matchID uuid.UUID) (Match, error) {
	match, ok := f.matches[matchID]
	if !ok {
		return Match{}, service.ErrNotFound
	}
	return match, nil
}

func (f *fakeStore) ListParticipants(_ context.Context, matchIDs []uuid.UUID) (map[uuid.UUID][]Participant, error) {
	result := make(map[uuid.UUID][]Participant, len(matchIDs))
	for _, matchID := range matchIDs {
		result[matchID] = append([]Participant(nil), f.participants[matchID]...)
	}
	return result, nil
}

func (f *fakeStore) ListEvents(_ context.Context, matchID uuid.UUID) ([]Event, error) {
	if f.listEventsErr != nil {
		return nil, f.listEventsErr
	}
	return append([]Event(nil), f.events[matchID]...), nil
}

func (f *fakeStore) ListGroupMatches(ctx context.Context, groupID uuid.UUID, query ListQuery) ([]Match, error) {
	return f.list(query, func(match Match) bool {
		return match.GroupID == groupID
	}), nil
}

func (f *fakeStore) ListUserMatches(_ context.Context, userID uuid.UUID, query ListQuery) ([]Match, error) {
	return f.list(query, func(match Match) bool {
		for _, participant := range f.participants[match.ID] {
			if participant.UserID == userID {
				return true
			}
		}
		return false
	}), nil
}

func (f *fakeStore) list(query ListQuery, include func(Match) bool) []Match {
	result := make([]Match, 0)
	for _, match := range f.matches {
		if !include(match) {
			continue
		}
		if query.Sport != "" && match.Sport != query.Sport {
			continue
		}
		if query.Format != "" && match.Format != query.Format {
			continue
		}
		if query.State != "" && match.State != query.State {
			continue
		}
		if query.Player != nil {
			found := false
			for _, participant := range f.participants[match.ID] {
				if participant.UserID == *query.Player {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if query.CursorTime != nil && query.CursorID != nil {
			if !match.CreatedAt.Before(*query.CursorTime) &&
				!(match.CreatedAt.Equal(*query.CursorTime) && bytes.Compare(match.ID[:], query.CursorID[:]) < 0) {
				continue
			}
		}
		result = append(result, match)
	}
	sort.Slice(result, func(i, j int) bool {
		if !result[i].CreatedAt.Equal(result[j].CreatedAt) {
			return result[i].CreatedAt.After(result[j].CreatedAt)
		}
		return bytes.Compare(result[i].ID[:], result[j].ID[:]) > 0
	})
	if query.Limit > 0 && len(result) > query.Limit {
		result = result[:query.Limit]
	}
	return result
}

func (f *fakeStore) JoinMatch(_ context.Context, input JoinInput) (MutationResult, error) {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return MutationResult{}, service.ErrNotFound
	}
	participants := f.participants[input.MatchID]
	for _, participant := range participants {
		if participant.UserID == input.UserID {
			return MutationResult{Changed: false, Revision: match.Revision, State: match.State}, nil
		}
	}
	if match.State != StateOpen {
		return MutationResult{}, service.ErrConflict
	}
	membership, ok := f.memberships[match.GroupID][input.UserID]
	if !ok || membership.UserID != input.UserID || membership.GroupID != match.GroupID || membership.Role == "" {
		return MutationResult{}, service.ErrNotFound
	}
	count := 0
	for _, participant := range participants {
		if participant.Side == input.Side {
			count++
		}
	}
	if count >= slotCapacity(match.Format) {
		return MutationResult{}, service.ErrConflict
	}
	acceptedAt := input.AcceptedAt
	participants = append(participants, Participant{
		UserID:            input.UserID,
		Name:              f.names[input.UserID],
		Side:              input.Side,
		AcceptedAt:        &acceptedAt,
		GroupMemberAtPlay: true,
	})
	f.participants[input.MatchID] = participants
	data, _ := json.Marshal(map[string]string{"side": input.Side})
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "joined",
		ActorID:   &input.UserID,
		Data:      data,
		CreatedAt: input.AcceptedAt,
	})
	match.Revision++
	f.matches[input.MatchID] = match
	return MutationResult{Changed: true, Revision: match.Revision, State: match.State}, nil
}

func (f *fakeStore) MarkResultPending(_ context.Context, input ResultTransition) (MutationResult, error) {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return MutationResult{}, service.ErrNotFound
	}
	if match.State != StateOpen {
		return MutationResult{}, service.ErrConflict
	}
	match.State = StatePending
	score := input.Score
	match.Score = &score
	userID := input.UserID
	match.SubmittedBy = &userID
	submittedAt := input.SubmittedAt
	match.SubmittedAt = &submittedAt
	match.Revision++
	f.matches[input.MatchID] = match
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "submitted",
		ActorID:   &userID,
		Data:      json.RawMessage(`{}`),
		CreatedAt: input.SubmittedAt,
	})
	f.recordNotification(input.MatchID, NotificationResultSubmitted, input.NotificationRecipients)
	return MutationResult{Changed: true, Revision: match.Revision, State: StatePending}, nil
}

func (f *fakeStore) ListDisputes(_ context.Context, matchID uuid.UUID) ([]Dispute, error) {
	return append([]Dispute(nil), f.disputes[matchID]...), nil
}

func (f *fakeStore) ConfirmResult(_ context.Context, input ConfirmTransition) (MutationResult, error) {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return MutationResult{}, service.ErrNotFound
	}
	if match.State != StatePending {
		return MutationResult{}, service.ErrConflict
	}
	match.State = StateValid
	confirmer := input.UserID
	match.ConfirmedBy = &confirmer
	confirmedAt := input.ConfirmedAt
	match.ConfirmedAt = &confirmedAt
	if match.ValidAt == nil {
		match.ValidAt = &confirmedAt
	}
	match.Revision++
	f.matches[input.MatchID] = match
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "confirmed",
		ActorID:   &confirmer,
		Data:      json.RawMessage(`{}`),
		CreatedAt: input.ConfirmedAt,
	})
	f.recordNotification(input.MatchID, NotificationResultConfirmed, input.NotificationRecipients)
	f.jobs = append(f.jobs, "engagement_confirmation")
	if !match.Friendly && !input.Friendly {
		f.jobs = append(f.jobs, "rating_apply")
	}
	return MutationResult{Changed: true, Revision: match.Revision, State: StateValid}, nil
}

func (f *fakeStore) CreateDispute(_ context.Context, input DisputeTransition) (Dispute, MutationResult, error) {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return Dispute{}, MutationResult{}, service.ErrNotFound
	}
	if match.State != StatePending {
		return Dispute{}, MutationResult{}, service.ErrConflict
	}
	for _, existing := range f.disputes[input.MatchID] {
		if existing.Status == DisputeStatusOpen {
			if existing.OpenedBy == input.UserID {
				return existing, MutationResult{Changed: false, Revision: match.Revision, State: match.State}, nil
			}
			return Dispute{}, MutationResult{}, service.ErrConflict
		}
	}
	dispute := Dispute{
		ID:        input.DisputeID,
		MatchID:   input.MatchID,
		OpenedBy:  input.UserID,
		Reason:    input.Reason,
		Status:    DisputeStatusOpen,
		CreatedAt: input.CreatedAt,
	}
	f.disputes[input.MatchID] = append([]Dispute{dispute}, f.disputes[input.MatchID]...)
	match.State = StateDisputed
	match.HasOpenDispute = true
	match.Revision++
	f.matches[input.MatchID] = match
	actor := input.UserID
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "disputed",
		ActorID:   &actor,
		Data:      json.RawMessage(`{}`),
		CreatedAt: input.CreatedAt,
	})
	f.recordNotification(input.MatchID, NotificationMatchDisputed, input.NotificationRecipients)
	return dispute, MutationResult{Changed: true, Revision: match.Revision, State: StateDisputed}, nil
}

func (f *fakeStore) ResolveMatch(_ context.Context, input ResolveTransition) (MutationResult, error) {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return MutationResult{}, service.ErrNotFound
	}
	if match.State != StateDisputed {
		return MutationResult{}, service.ErrConflict
	}
	for index := range f.disputes[input.MatchID] {
		if f.disputes[input.MatchID][index].Status == DisputeStatusOpen {
			resolution := input.Resolution
			actor := input.ActorID
			now := input.Now
			f.disputes[input.MatchID][index].Status = DisputeStatusResolved
			f.disputes[input.MatchID][index].Resolution = &resolution
			f.disputes[input.MatchID][index].ResolvedBy = &actor
			f.disputes[input.MatchID][index].ResolvedAt = &now
		}
	}
	target := StateVoided
	if input.Resolution == DisputeResolutionValid {
		target = StateValid
	}
	match.State = target
	if target == StateValid && match.ValidAt == nil {
		validAt := input.Now
		match.ValidAt = &validAt
	}
	match.HasOpenDispute = false
	match.Revision++
	f.matches[input.MatchID] = match
	actor := input.ActorID
	data, _ := json.Marshal(map[string]string{"resolution": input.Resolution})
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "resolved",
		ActorID:   &actor,
		Data:      data,
		CreatedAt: input.Now,
	})
	notificationType := NotificationResultVoided
	if target == StateValid {
		notificationType = NotificationResultConfirmed
	}
	f.recordNotification(input.MatchID, notificationType, input.NotificationRecipients)
	if target == StateValid {
		if !match.Friendly && !input.Friendly {
			f.jobs = append(f.jobs, "rating_apply")
		}
		f.jobs = append(f.jobs, "engagement_match_valid")
	}
	return MutationResult{Changed: true, Revision: match.Revision, State: target}, nil
}

func (f *fakeStore) EditMatch(_ context.Context, input EditTransition) (MutationResult, error) {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return MutationResult{}, service.ErrNotFound
	}
	if match.State != StatePending && match.State != StateDisputed {
		return MutationResult{}, service.ErrConflict
	}
	newState := match.State
	if input.State != nil {
		newState = *input.State
	}
	if newState == StatePending && match.State != StatePending {
		return MutationResult{}, service.ErrConflict
	}
	if newState != StatePending && newState != StateValid && newState != StateVoided {
		return MutationResult{}, service.ErrConflict
	}
	if newState != StateVoided && input.Score == nil && match.Score == nil {
		return MutationResult{}, service.ErrConflict
	}
	if input.Score != nil {
		score := *input.Score
		match.Score = &score
	}
	match.State = newState
	if newState == StateValid && match.ValidAt == nil {
		validAt := input.Now
		match.ValidAt = &validAt
	}
	if match.SubmittedAt == nil {
		submittedAt := input.Now
		match.SubmittedAt = &submittedAt
	}
	if newState == StateValid || newState == StateVoided {
		for index := range f.disputes[input.MatchID] {
			if f.disputes[input.MatchID][index].Status == DisputeStatusOpen {
				resolution := newState
				actor := input.ActorID
				now := input.Now
				f.disputes[input.MatchID][index].Status = DisputeStatusResolved
				f.disputes[input.MatchID][index].Resolution = &resolution
				f.disputes[input.MatchID][index].ResolvedBy = &actor
				f.disputes[input.MatchID][index].ResolvedAt = &now
			}
		}
		match.HasOpenDispute = false
	}
	match.Revision++
	f.matches[input.MatchID] = match
	actor := input.ActorID
	data, _ := json.Marshal(map[string]string{"state": newState})
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "edited",
		ActorID:   &actor,
		Data:      data,
		CreatedAt: input.Now,
	})
	if newState == StateValid || newState == StateVoided {
		notificationType := NotificationResultVoided
		if newState == StateValid {
			notificationType = NotificationResultConfirmed
		}
		f.recordNotification(input.MatchID, notificationType, input.NotificationRecipients)
	}
	if newState == StateValid {
		if !match.Friendly && !input.Friendly {
			f.jobs = append(f.jobs, "rating_apply")
		}
		f.jobs = append(f.jobs, "engagement_match_valid")
	}
	return MutationResult{Changed: true, Revision: match.Revision, State: newState}, nil
}

func (f *fakeStore) RemindOpenMatch(_ context.Context, matchID uuid.UUID, _ time.Time) error {
	match, ok := f.matches[matchID]
	if !ok || match.State != StateOpen {
		return nil
	}
	f.reminders = append(f.reminders, matchID)
	recipients := make([]uuid.UUID, 0, len(f.participants[matchID]))
	for _, participant := range f.participants[matchID] {
		recipients = append(recipients, participant.UserID)
	}
	f.recordNotification(matchID, NotificationMatchReminder, recipients)
	return nil
}

func (f *fakeStore) ExpireMatch(_ context.Context, matchID uuid.UUID, now time.Time) (MutationResult, error) {
	match, ok := f.matches[matchID]
	if !ok {
		return MutationResult{}, nil
	}
	if match.State != StateOpen {
		return MutationResult{Changed: false, Revision: match.Revision, State: match.State}, nil
	}
	match.State = StateExpired
	match.Revision++
	f.matches[matchID] = match
	f.events[matchID] = append(f.events[matchID], Event{
		ID:        uuid.New(),
		Type:      "expired",
		Data:      json.RawMessage(`{}`),
		CreatedAt: now,
	})
	return MutationResult{Changed: true, Revision: match.Revision, State: StateExpired}, nil
}

func (f *fakeStore) AutoValidateMatch(_ context.Context, matchID uuid.UUID, now time.Time) (MutationResult, error) {
	match, ok := f.matches[matchID]
	if !ok {
		return MutationResult{}, nil
	}
	if match.State != StatePending {
		return MutationResult{Changed: false, Revision: match.Revision, State: match.State}, nil
	}
	match.State = StateValid
	if match.ValidAt == nil {
		validAt := now
		match.ValidAt = &validAt
	}
	match.Revision++
	f.matches[matchID] = match
	f.events[matchID] = append(f.events[matchID], Event{
		ID:        uuid.New(),
		Type:      "auto_validated",
		Data:      json.RawMessage(`{}`),
		CreatedAt: now,
	})
	recipients := make([]uuid.UUID, 0, len(f.participants[matchID]))
	for _, participant := range f.participants[matchID] {
		recipients = append(recipients, participant.UserID)
	}
	f.recordNotification(matchID, NotificationResultConfirmed, recipients)
	if !match.Friendly {
		f.jobs = append(f.jobs, "rating_apply")
	}
	f.jobs = append(f.jobs, "engagement_match_valid")
	return MutationResult{Changed: true, Revision: match.Revision, State: StateValid}, nil
}

type fakeSessions struct {
	active bool
	err    error
}

func (s *fakeSessions) SessionActive(_ context.Context, _ []byte) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	return s.active, nil
}

type fixture struct {
	svc      *Service
	store    *fakeStore
	sessions *fakeSessions
	broker   UpdateBroker
	clock    time.Time
	group    uuid.UUID
	owner    uuid.UUID
	admin    uuid.UUID
	member   uuid.UUID
	out      uuid.UUID
	extra    uuid.UUID
}

var fixedNow = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWithBroker(t, newTestBroker())
}

func newFixtureWithBroker(t *testing.T, broker UpdateBroker) *fixture {
	t.Helper()
	store := newFakeStore()
	sessions := &fakeSessions{active: true}
	f := &fixture{
		store:    store,
		sessions: sessions,
		broker:   broker,
		clock:    fixedNow,
		group:    uuid.New(),
		owner:    uuid.New(),
		admin:    uuid.New(),
		member:   uuid.New(),
		out:      uuid.New(),
		extra:    uuid.New(),
	}
	store.names[f.owner] = "Owner"
	store.names[f.admin] = "Admin"
	store.names[f.member] = "Member"
	store.names[f.out] = "Outsider"
	store.names[f.extra] = "Extra"
	store.groups[f.group] = GroupContext{ID: f.group, Name: "Demo Group", Settings: groups.DefaultSettings()}
	store.memberships[f.group] = map[uuid.UUID]policy.Membership{
		f.owner:  {UserID: f.owner, GroupID: f.group, Role: policy.RoleOwner},
		f.admin:  {UserID: f.admin, GroupID: f.group, Role: policy.RoleAdmin},
		f.member: {UserID: f.member, GroupID: f.group, Role: policy.RoleMember},
	}
	f.svc = NewService(store, policy.NewPolicyService(), groups.NewRules(), broker, sessions, Timings{}, nil)
	f.svc.now = func() time.Time { return f.clock }
	return f
}

func (f *fixture) setSettings(t *testing.T, mutate func(*groups.GroupSettings)) {
	t.Helper()
	context := f.store.groups[f.group]
	mutate(&context.Settings)
	f.store.groups[f.group] = context
}

func intPtr(value int) *int { return &value }

func TestCreateMatchLobby(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	detail, err := f.svc.CreateGroupMatch(ctx, f.member, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if detail.ID == uuid.Nil || detail.GroupID != f.group ||
		detail.CreatedBy != f.member || detail.State != StateOpen || detail.BestOf != 1 ||
		detail.Sport != SportFoosball || detail.Format != FormatSingles || detail.Revision != 1 || !detail.CreatedAt.Equal(f.clock) {
		t.Errorf("detail = %+v", detail)
	}
	if len(detail.Participants) != 1 || detail.Participants[0].UserID != f.member ||
		detail.Participants[0].Name != "Member" || detail.Participants[0].Side != SideA ||
		detail.Participants[0].AcceptedAt == nil || !detail.Participants[0].AcceptedAt.Equal(f.clock) ||
		!detail.Participants[0].GroupMemberAtPlay {
		t.Errorf("participants = %+v", detail.Participants)
	}
	if len(detail.OpenSlots) != 1 || detail.OpenSlots[0] != SideB {
		t.Errorf("open slots = %v, want [B]", detail.OpenSlots)
	}
	if len(detail.Events) != 1 || detail.Events[0].Type != "created" || detail.Events[0].ActorID == nil ||
		*detail.Events[0].ActorID != f.member || string(detail.Events[0].Data) != `{"friendly":false}` {
		t.Errorf("events = %+v", detail.Events)
	}

	// Non-members get not found; nil actor gets unauthenticated.
	if _, err := f.svc.CreateGroupMatch(ctx, f.member, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles, BestOf: intPtr(11)}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("group out-of-range best_of error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.CreateGroupMatch(ctx, f.out, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("outsider create error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.CreateGroupMatch(ctx, uuid.Nil, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles}); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("nil actor create error = %v, want ErrUnauthenticated", err)
	}

	// Fixed group best_of: omitted fills the fixed value, a different value is
	// rejected, and a disabled sport is rejected.
	f.setSettings(t, func(settings *groups.GroupSettings) {
		settings.Sports[SportFoosball] = groups.SportSettings{Enabled: true, BestOf: groups.BestOf{Fixed: true, Value: 3}}
		settings.Sports[SportTableTennis] = groups.SportSettings{Enabled: false}
	})
	detail, err = f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatDoubles})
	if err != nil || detail.BestOf != 3 {
		t.Fatalf("fixed best_of create = %+v, %v; want best_of 3", detail, err)
	}
	if len(detail.OpenSlots) != 3 || detail.OpenSlots[0] != SideA || detail.OpenSlots[1] != SideB || detail.OpenSlots[2] != SideB {
		t.Errorf("doubles open slots = %v, want [A B B]", detail.OpenSlots)
	}
	if _, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles, BestOf: intPtr(5)}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("mismatched best_of error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportTableTennis, Format: FormatSingles}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("disabled sport error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: "chess", Format: FormatSingles}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("unknown sport error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: "triples"}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("unknown format error = %v, want ErrValidation", err)
	}

	// match_creation admins: members are forbidden, owner/admin allowed.
	f.setSettings(t, func(settings *groups.GroupSettings) {
		settings.MatchCreation = groups.MatchCreationAdmins
	})
	if _, err := f.svc.CreateGroupMatch(ctx, f.member, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles}); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("member under admins policy error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.CreateGroupMatch(ctx, f.admin, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles}); err != nil {
		t.Errorf("admin under admins policy error = %v, want nil", err)
	}

}

func TestJoinDirect(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	groupMatch, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	stream, err := f.svc.SubscribeMatch(ctx, f.owner, []byte("session"), groupMatch.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(owner) error = %v", err)
	}
	defer stream.Unsubscribe()

	if _, err := f.svc.Join(ctx, f.out, groupMatch.ID, SideB); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("outsider join error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Join(ctx, f.member, groupMatch.ID, "C"); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid side error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.Join(ctx, f.member, uuid.New(), SideB); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("missing match join error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Join(ctx, uuid.Nil, groupMatch.ID, SideB); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("nil actor join error = %v, want ErrUnauthenticated", err)
	}

	f.clock = f.clock.Add(time.Minute)
	joined, err := f.svc.Join(ctx, f.member, groupMatch.ID, SideB)
	if err != nil {
		t.Fatalf("Join(member) error = %v", err)
	}
	if joined.Revision != 2 || len(joined.Participants) != 2 || len(joined.OpenSlots) != 0 {
		t.Fatalf("joined revision = %d, participants = %+v, open slots = %v", joined.Revision, joined.Participants, joined.OpenSlots)
	}
	var joiner *Participant
	for index := range joined.Participants {
		if joined.Participants[index].UserID == f.member {
			joiner = &joined.Participants[index]
		}
	}
	if joiner == nil || joiner.Side != SideB || joiner.AcceptedAt == nil || !joiner.AcceptedAt.Equal(f.clock) || !joiner.GroupMemberAtPlay {
		t.Errorf("joiner = %+v", joiner)
	}
	if len(joined.Events) != 2 || joined.Events[1].Type != "joined" || joined.Events[1].ActorID == nil || *joined.Events[1].ActorID != f.member {
		t.Errorf("events = %+v", joined.Events)
	}

	update := expectStreamUpdate(t, stream.Updates, StateOpen, 2)
	snapshot := decodeSnapshot(t, update)
	if snapshot.MatchID != groupMatch.ID || snapshot.State != StateOpen || snapshot.Revision != 2 ||
		snapshot.Match == nil || len(snapshot.Match.Participants) != 2 || len(snapshot.Match.OpenSlots) != 0 {
		t.Errorf("join snapshot = %+v", snapshot)
	}
	expectNoUpdate(t, stream.Updates)

	// Joining again is idempotent, even with a different side: detail only,
	// no event, revision bump, or publish.
	beforeEvents := len(f.store.events[groupMatch.ID])
	idempotent, err := f.svc.Join(ctx, f.member, groupMatch.ID, SideA)
	if err != nil || idempotent.Revision != 2 || len(idempotent.Participants) != 2 || len(idempotent.Events) != beforeEvents {
		t.Errorf("idempotent join = %+v, %v", idempotent, err)
	}
	for _, participant := range idempotent.Participants {
		if participant.UserID == f.member && participant.Side != SideB {
			t.Errorf("idempotent join changed side = %q, want B", participant.Side)
		}
	}
	if got := f.store.matches[groupMatch.ID].Revision; got != 2 {
		t.Errorf("revision after idempotent join = %d, want 2", got)
	}
	expectNoUpdate(t, stream.Updates)
}

func TestJoinConflictAndFullSide(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	full, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(full) error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, full.ID, SideB); err != nil {
		t.Fatalf("Join(full member) error = %v", err)
	}
	// Full match: another group member gets a conflict.
	if _, err := f.svc.Join(ctx, f.admin, full.ID, SideA); !errors.Is(err, service.ErrConflict) {
		t.Errorf("full match join error = %v, want ErrConflict", err)
	}
	if got := f.store.matches[full.ID].Revision; got != 2 {
		t.Errorf("revision after rejected join = %d, want 2", got)
	}

	// Doubles side capacity: a third player cannot claim the full side.
	doubles, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatDoubles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(doubles) error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.admin, doubles.ID, SideA); err != nil {
		t.Fatalf("Join(doubles admin) error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, doubles.ID, SideA); !errors.Is(err, service.ErrConflict) {
		t.Errorf("full side join error = %v, want ErrConflict", err)
	}

	// Non-open match: submitting fills the match and moves it to pending.
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, full.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.admin, full.ID, SideA); !errors.Is(err, service.ErrConflict) {
		t.Errorf("pending match join error = %v, want ErrConflict", err)
	}
}

func TestListsAndPagination(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	create := func(at time.Time, actor uuid.UUID, sport, format string) MatchDetail {
		t.Helper()
		f.clock = at
		detail, err := f.svc.CreateGroupMatch(ctx, actor, f.group, CreateInput{Sport: sport, Format: format})
		if err != nil {
			t.Fatalf("CreateGroupMatch(%s) error = %v", sport, err)
		}
		return detail
	}
	first := create(fixedNow, f.owner, SportFoosball, FormatSingles)
	second := create(fixedNow.Add(time.Minute), f.member, SportFoosball, FormatDoubles)
	third := create(fixedNow.Add(2*time.Minute), f.owner, SportTableTennis, FormatSingles)
	page, err := f.svc.ListGroupMatches(ctx, f.member, f.group, ListParams{})
	if err != nil {
		t.Fatalf("ListGroupMatches() error = %v", err)
	}
	if page.NextCursor != nil || len(page.Matches) != 3 {
		t.Fatalf("page = %+v", page)
	}
	if page.Matches[0].ID != third.ID || page.Matches[1].ID != second.ID || page.Matches[2].ID != first.ID {
		t.Errorf("group order = %v, %v, %v", page.Matches[0].ID, page.Matches[1].ID, page.Matches[2].ID)
	}
	if page.Matches[0].Participants == nil || page.Matches[0].OpenSlots == nil {
		t.Errorf("list item missing participants/open slots: %+v", page.Matches[0])
	}

	// Cursor pagination with limit 2: first page has two and a cursor, the
	// second page has the remaining match and no cursor.
	page, err = f.svc.ListGroupMatches(ctx, f.member, f.group, ListParams{Limit: 2})
	if err != nil || len(page.Matches) != 2 || page.NextCursor == nil {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	if page.Matches[0].ID != third.ID || page.Matches[1].ID != second.ID {
		t.Errorf("first page ids = %v, %v", page.Matches[0].ID, page.Matches[1].ID)
	}
	page, err = f.svc.ListGroupMatches(ctx, f.member, f.group, ListParams{Limit: 2, Cursor: *page.NextCursor})
	if err != nil || len(page.Matches) != 1 || page.NextCursor != nil || page.Matches[0].ID != first.ID {
		t.Fatalf("second page = %+v, %v", page, err)
	}

	// Filters: sport, format, state and player.
	filtered, err := f.svc.ListGroupMatches(ctx, f.member, f.group, ListParams{
		Sport: SportFoosball, Format: FormatDoubles, State: StateOpen, Player: &f.member,
	})
	if err != nil || len(filtered.Matches) != 1 || filtered.Matches[0].ID != second.ID {
		t.Errorf("filtered list = %+v, %v", filtered, err)
	}
	filtered, err = f.svc.ListGroupMatches(ctx, f.member, f.group, ListParams{Player: &f.owner})
	if err != nil || len(filtered.Matches) != 2 {
		t.Errorf("owner-filtered list = %+v, %v, want 2", filtered, err)
	}

	invalid := []ListParams{
		{Limit: 101},
		{Limit: -1},
		{Cursor: "not-a-cursor"},
		{Sport: "chess"},
		{Format: "triples"},
		{State: "cancelled"},
	}
	for _, params := range invalid {
		if _, err := f.svc.ListGroupMatches(ctx, f.member, f.group, params); !errors.Is(err, service.ErrValidation) {
			t.Errorf("ListGroupMatches(%+v) error = %v, want ErrValidation", params, err)
		}
	}
	if _, err := f.svc.ListGroupMatches(ctx, f.out, f.group, ListParams{}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("outsider group list error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.ListGroupMatches(ctx, uuid.Nil, f.group, ListParams{}); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("nil actor group list error = %v, want ErrUnauthenticated", err)
	}

	// /me/matches includes group matches for the caller.
	myPage, err := f.svc.ListMyMatches(ctx, f.owner, ListParams{})
	if err != nil || len(myPage.Matches) != 2 || myPage.NextCursor != nil {
		t.Fatalf("my matches = %+v, %v", myPage, err)
	}
	if myPage.Matches[0].ID != third.ID || myPage.Matches[1].ID != first.ID {
		t.Errorf("my match order = %+v", myPage.Matches)
	}
	memberPage, err := f.svc.ListMyMatches(ctx, f.member, ListParams{})
	if err != nil || len(memberPage.Matches) != 1 || memberPage.Matches[0].ID != second.ID {
		t.Errorf("member matches = %+v, %v", memberPage, err)
	}
	myPage, err = f.svc.ListMyMatches(ctx, f.owner, ListParams{Limit: 1})
	if err != nil || len(myPage.Matches) != 1 || myPage.NextCursor == nil || myPage.Matches[0].ID != third.ID {
		t.Fatalf("my first page = %+v, %v", myPage, err)
	}
	myPage, err = f.svc.ListMyMatches(ctx, f.owner, ListParams{Limit: 1, Cursor: *myPage.NextCursor})
	if err != nil || len(myPage.Matches) != 1 || myPage.NextCursor != nil || myPage.Matches[0].ID != first.ID {
		t.Fatalf("my second page = %+v, %v", myPage, err)
	}
	if _, err := f.svc.ListMyMatches(ctx, uuid.Nil, ListParams{}); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("my matches nil actor error = %v, want ErrUnauthenticated", err)
	}
}

func TestSubmitResultFlow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	makeFullSingles := func(sport string, bestOf *int) MatchDetail {
		t.Helper()
		detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: sport, Format: FormatSingles, BestOf: bestOf})
		if err != nil {
			t.Fatalf("create match error = %v", err)
		}
		detail, err = f.svc.Join(ctx, f.member, detail.ID, SideB)
		if err != nil {
			t.Fatalf("join match error = %v", err)
		}
		return detail
	}

	// Unfilled roster: conflict.
	openOnly, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("create open match error = %v", err)
	}
	if _, err := f.svc.SubmitResult(ctx, f.owner, openOnly.ID, ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("unfilled roster submit error = %v, want ErrConflict", err)
	}

	// Non-participant: not found (outsiders to the match).
	full := makeFullSingles(SportFoosball, nil)
	if _, err := f.svc.SubmitResult(ctx, f.out, full.ID, ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("non-participant submit error = %v, want ErrNotFound", err)
	}
	// Unknown match: not found; nil actor: unauthenticated.
	if _, err := f.svc.SubmitResult(ctx, f.owner, uuid.New(), ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("unknown match submit error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.SubmitResult(ctx, uuid.Nil, full.ID, ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("nil actor submit error = %v, want ErrUnauthenticated", err)
	}
	// Invalid score: validation.
	if _, err := f.svc.SubmitResult(ctx, f.owner, full.ID, ResultInput{Final: []int{10, 9}}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid score submit error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.SubmitResult(ctx, f.owner, full.ID, ResultInput{Final: []int{10, 7}, GamesPresent: true, Games: [][]int{{11, 9}}}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("bo1 with games error = %v, want ErrValidation", err)
	}

	// Submission moves open -> pending and returns preview null.
	f.clock = f.clock.Add(time.Minute)
	response, err := f.svc.SubmitResult(ctx, f.owner, full.ID, ResultInput{Final: []int{10, 7}})
	if err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	if response.Match.ID != full.ID || response.Match.State != StatePending || response.Preview != nil {
		t.Errorf("response = %+v", response)
	}
	stored := f.store.matches[full.ID]
	if stored.State != StatePending || stored.Revision != 3 || stored.Score == nil || len(stored.Score.Final) != 2 || stored.Score.Final[0] != 10 ||
		stored.Score.Final[1] != 7 || stored.Score.Games != nil || stored.SubmittedBy == nil || *stored.SubmittedBy != f.owner ||
		stored.SubmittedAt == nil || !stored.SubmittedAt.Equal(f.clock) {
		t.Errorf("stored match = %+v", stored)
	}
	if events := f.store.events[full.ID]; len(events) != 3 || events[2].Type != "submitted" {
		t.Errorf("events = %+v", events)
	}

	// Idempotent retry: same submitter and score returns the same response and
	// does not append another event or bump the revision.
	retry, err := f.svc.SubmitResult(ctx, f.owner, full.ID, ResultInput{Final: []int{10, 7}})
	if err != nil || retry.Match != response.Match || retry.Preview != nil {
		t.Errorf("idempotent retry = %+v, %v; want %+v", retry, err, response)
	}
	if events := f.store.events[full.ID]; len(events) != 3 {
		t.Errorf("events after retry = %d, want 3", len(events))
	}
	if got := f.store.matches[full.ID].Revision; got != 3 {
		t.Errorf("revision after retry = %d, want 3", got)
	}
	// Different score or different submitter while pending: conflict.
	if _, err := f.svc.SubmitResult(ctx, f.owner, full.ID, ResultInput{Final: []int{10, 8}}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("different score retry error = %v, want ErrConflict", err)
	}
	if _, err := f.svc.SubmitResult(ctx, f.member, full.ID, ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("different submitter retry error = %v, want ErrConflict", err)
	}

	// Non-open state other than pending: conflict.
	other := makeFullSingles(SportFoosball, nil)
	f.store.matches[other.ID] = func() Match {
		match := f.store.matches[other.ID]
		match.State = StateValid
		return match
	}()
	if _, err := f.svc.SubmitResult(ctx, f.owner, other.ID, ResultInput{Final: []int{10, 7}}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("valid match submit error = %v, want ErrConflict", err)
	}

	// best_of > 1 stores games; table tennis target is 11.
	three := makeFullSingles(SportTableTennis, intPtr(3))
	f.clock = f.clock.Add(2 * time.Minute)
	if _, err := f.svc.SubmitResult(ctx, f.member, three.ID, ResultInput{
		Final:        []int{1, 2},
		Games:        [][]int{{11, 9}, {9, 11}, {7, 11}},
		GamesPresent: true,
	}); err != nil {
		t.Fatalf("bo3 SubmitResult() error = %v", err)
	}
	threeStored := f.store.matches[three.ID]
	if threeStored.State != StatePending || threeStored.Score == nil || len(threeStored.Score.Games) != 3 ||
		threeStored.Score.Final[0] != 1 || threeStored.Score.Final[1] != 2 || threeStored.SubmittedBy == nil || *threeStored.SubmittedBy != f.member {
		t.Errorf("bo3 stored = %+v", threeStored)
	}
}

func expectStreamUpdate(t *testing.T, updates <-chan StreamUpdate, wantState string, wantRevision int64) StreamUpdate {
	t.Helper()
	select {
	case update, ok := <-updates:
		if !ok {
			t.Fatal("update stream closed, want update")
		}
		if update.State != wantState || update.Revision != wantRevision {
			t.Errorf("update state/revision = %q/%d, want %q/%d", update.State, update.Revision, wantState, wantRevision)
		}
		return update
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for update state %q revision %d", wantState, wantRevision)
		return StreamUpdate{}
	}
}

func expectNoUpdate(t *testing.T, updates <-chan StreamUpdate) {
	t.Helper()
	select {
	case update := <-updates:
		t.Errorf("unexpected update: %+v", update)
	default:
	}
}

func expectClosed(t *testing.T, updates <-chan StreamUpdate) {
	t.Helper()
	select {
	case update, ok := <-updates:
		if ok {
			t.Errorf("received update %+v, want closed stream", update)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for stream close")
	}
}

func decodeSnapshot(t *testing.T, update StreamUpdate) Snapshot {
	t.Helper()
	var snapshot Snapshot
	if err := json.Unmarshal(update.JSON, &snapshot); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	return snapshot
}

func expectSingleSnapshot(t *testing.T, recorder *testBroker, wantState string, wantRevision int64) Snapshot {
	t.Helper()
	snapshots := recorder.take()
	if len(snapshots) != 1 {
		t.Fatalf("published snapshots = %d (%+v), want 1 state %q revision %d", len(snapshots), snapshots, wantState, wantRevision)
	}
	if snapshots[0].State != wantState || snapshots[0].Revision != wantRevision {
		t.Errorf("published snapshot state/revision = %q/%d, want %q/%d", snapshots[0].State, snapshots[0].Revision, wantState, wantRevision)
	}
	return snapshots[0]
}

func expectNoPublished(t *testing.T, recorder *testBroker) {
	t.Helper()
	if snapshots := recorder.take(); len(snapshots) != 0 {
		t.Errorf("unexpected published snapshots = %+v", snapshots)
	}
}

func TestLiveMatchUpdates(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	groupMatch, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}

	stream, err := f.svc.SubscribeMatch(ctx, f.member, []byte("member-session"), groupMatch.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(member) error = %v", err)
	}
	defer stream.Unsubscribe()

	if stream.Initial.State != StateOpen || stream.Initial.Revision != 1 {
		t.Errorf("initial state/revision = %q/%d, want open/1", stream.Initial.State, stream.Initial.Revision)
	}
	initial := decodeSnapshot(t, stream.Initial)
	if initial.MatchID != groupMatch.ID || initial.State != StateOpen || initial.Revision != 1 || initial.Match == nil {
		t.Fatalf("initial snapshot = %+v", initial)
	}
	if len(initial.Match.Participants) != 1 || initial.Match.Participants[0].UserID != f.owner ||
		initial.Match.Participants[0].Name != "Owner" || initial.Match.Participants[0].Side != SideA {
		t.Errorf("initial participants = %+v", initial.Match.Participants)
	}
	if len(initial.Match.OpenSlots) != 1 || initial.Match.OpenSlots[0] != SideB {
		t.Errorf("initial open slots = %v, want [B]", initial.Match.OpenSlots)
	}
	if len(initial.Match.Events) != 1 || initial.Match.Events[0].Type != "created" {
		t.Errorf("initial events = %+v", initial.Match.Events)
	}
	var raw map[string]any
	if err := json.Unmarshal(stream.Initial.JSON, &raw); err != nil {
		t.Fatalf("unmarshal raw initial snapshot: %v", err)
	}
	matchRaw, ok := raw["match"].(map[string]any)
	if !ok {
		t.Fatalf("raw snapshot match = %#v, want object", raw["match"])
	}
	eventsRaw, ok := matchRaw["events"].([]any)
	if !ok || len(eventsRaw) != 1 {
		t.Fatalf("raw snapshot events = %#v, want one compact event", matchRaw["events"])
	}
	eventRaw, _ := eventsRaw[0].(map[string]any)
	if _, exists := eventRaw["data"]; exists {
		t.Errorf("compact event leaked data: %#v", eventRaw)
	}

	if _, err := f.svc.SubscribeMatch(ctx, f.out, []byte("out-session"), groupMatch.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeMatch(outsider) error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.SubscribeMatch(ctx, uuid.Nil, []byte("session"), groupMatch.ID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("SubscribeMatch(nil actor) error = %v, want ErrUnauthenticated", err)
	}
	if _, err := f.svc.SubscribeMatch(ctx, f.owner, nil, groupMatch.ID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("SubscribeMatch(empty session) error = %v, want ErrUnauthenticated", err)
	}
	if _, err := f.svc.SubscribeMatch(ctx, f.owner, []byte("session"), uuid.New()); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeMatch(unknown match) error = %v, want ErrNotFound", err)
	}

	// Join publishes a revision 2 open snapshot after commit.
	f.clock = f.clock.Add(time.Minute)
	if _, err := f.svc.Join(ctx, f.member, groupMatch.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	update := expectStreamUpdate(t, stream.Updates, StateOpen, 2)
	snapshot := decodeSnapshot(t, update)
	if snapshot.MatchID != groupMatch.ID || snapshot.Match == nil ||
		len(snapshot.Match.Participants) != 2 || len(snapshot.Match.OpenSlots) != 0 {
		t.Errorf("join snapshot = %+v", snapshot)
	}
	expectNoUpdate(t, stream.Updates)

	// Submit publishes a live pending snapshot (stream stays open), and an
	// idempotent retry does not publish again.
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, groupMatch.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	update = expectStreamUpdate(t, stream.Updates, StatePending, 3)
	snapshot = decodeSnapshot(t, update)
	if snapshot.Match == nil || snapshot.Match.Score == nil || snapshot.Match.SubmittedBy == nil ||
		*snapshot.Match.SubmittedBy != f.owner || snapshot.Match.SubmittedAt == nil {
		t.Errorf("pending snapshot = %+v", snapshot)
	}
	expectNoUpdate(t, stream.Updates)
	if _, err := f.svc.SubmitResult(ctx, f.owner, groupMatch.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(retry) error = %v", err)
	}
	expectNoUpdate(t, stream.Updates)

	// Pending matches accept a subscription with their current snapshot.
	pendingStream, err := f.svc.SubscribeMatch(ctx, f.owner, []byte("owner-session"), groupMatch.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(pending) error = %v", err)
	}
	defer pendingStream.Unsubscribe()
	if pendingStream.Initial.State != StatePending || pendingStream.Initial.Revision != 3 {
		t.Errorf("pending initial = %q/%d, want pending/3", pendingStream.Initial.State, pendingStream.Initial.Revision)
	}

	// Confirm publishes a terminal valid snapshot to every stream and closes
	// the streams; terminal matches reject new subscriptions.
	if _, err := f.svc.Confirm(ctx, f.member, groupMatch.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	for name, updates := range map[string]<-chan StreamUpdate{"member": stream.Updates, "owner": pendingStream.Updates} {
		terminal := expectStreamUpdate(t, updates, StateValid, 4)
		snapshot := decodeSnapshot(t, terminal)
		if snapshot.MatchID != groupMatch.ID || snapshot.Match == nil || snapshot.Match.HasOpenDispute {
			t.Errorf("%s terminal snapshot = %+v", name, snapshot)
		}
		expectClosed(t, updates)
	}
	if _, err := f.svc.SubscribeMatch(ctx, f.member, []byte("member-session"), groupMatch.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeMatch(terminal) error = %v, want ErrConflict", err)
	}

	// A fresh open match stream closes on shutdown, and new subscriptions are
	// unavailable afterward.
	second, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(second) error = %v", err)
	}
	openStream, err := f.svc.SubscribeMatch(ctx, f.member, []byte("member-session"), second.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(second) error = %v", err)
	}
	defer openStream.Unsubscribe()
	f.svc.Shutdown()
	expectClosed(t, openStream.Updates)
	if _, err := f.svc.SubscribeMatch(ctx, f.member, []byte("member-session"), second.ID); !errors.Is(err, service.ErrUnavailable) {
		t.Errorf("SubscribeMatch(after shutdown) error = %v, want ErrUnavailable", err)
	}
}

func TestSubscribeMatchDisputedAndTerminalStates(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	stream, err := f.svc.SubscribeMatch(ctx, f.member, []byte("session"), detail.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(pending) error = %v", err)
	}
	defer stream.Unsubscribe()
	if stream.Initial.State != StatePending || stream.Initial.Revision != 3 {
		t.Errorf("pending initial = %q/%d, want pending/3", stream.Initial.State, stream.Initial.Revision)
	}

	if _, err := f.svc.Dispute(ctx, f.member, detail.ID, DisputeInput{Reason: "secret dispute reason"}); err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	update := expectStreamUpdate(t, stream.Updates, StateDisputed, 4)
	snapshot := decodeSnapshot(t, update)
	if snapshot.Match == nil || !snapshot.Match.HasOpenDispute {
		t.Errorf("disputed snapshot = %+v", snapshot)
	}
	if bytes.Contains(update.JSON, []byte("secret dispute reason")) {
		t.Errorf("disputed snapshot leaked dispute reason: %s", update.JSON)
	}
	disputedStream, err := f.svc.SubscribeMatch(ctx, f.owner, []byte("owner-session"), detail.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(disputed) error = %v", err)
	}
	defer disputedStream.Unsubscribe()
	if disputedStream.Initial.State != StateDisputed || disputedStream.Initial.Revision != 4 {
		t.Errorf("disputed initial = %q/%d, want disputed/4", disputedStream.Initial.State, disputedStream.Initial.Revision)
	}

	if _, err := f.svc.Resolve(ctx, f.admin, detail.ID, ResolveInput{Resolution: "valid"}); err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	for name, updates := range map[string]<-chan StreamUpdate{"member": stream.Updates, "owner": disputedStream.Updates} {
		terminal := expectStreamUpdate(t, updates, StateValid, 5)
		snapshot := decodeSnapshot(t, terminal)
		if snapshot.Match == nil || snapshot.Match.HasOpenDispute {
			t.Errorf("%s resolved snapshot = %+v", name, snapshot)
		}
		expectClosed(t, updates)
	}
	if _, err := f.svc.SubscribeMatch(ctx, f.owner, []byte("owner-session"), detail.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeMatch(terminal) error = %v, want ErrConflict", err)
	}
}

func TestResultMutationsPublishRevisionSnapshots(t *testing.T) {
	recorder := newTestBroker()
	f := newFixtureWithBroker(t, recorder)
	ctx := context.Background()

	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	expectNoPublished(t, recorder)

	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	joined := expectSingleSnapshot(t, recorder, StateOpen, 2)
	if joined.MatchID != detail.ID || joined.Match == nil || len(joined.Match.Participants) != 2 {
		t.Errorf("join snapshot = %+v", joined)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideA); err != nil {
		t.Fatalf("Join(retry) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[detail.ID].Revision; got != 2 {
		t.Errorf("revision after idempotent join = %d, want 2", got)
	}

	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	submitted := expectSingleSnapshot(t, recorder, StatePending, 3)
	if submitted.MatchID != detail.ID || submitted.Match == nil || submitted.Match.Score == nil ||
		submitted.Match.SubmittedBy == nil || *submitted.Match.SubmittedBy != f.owner {
		t.Errorf("submit snapshot = %+v", submitted)
	}
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(retry) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[detail.ID].Revision; got != 3 {
		t.Errorf("revision after idempotent submit = %d, want 3", got)
	}

	if _, err := f.svc.Confirm(ctx, f.member, detail.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	confirmed := expectSingleSnapshot(t, recorder, StateValid, 4)
	if confirmed.MatchID != detail.ID || confirmed.Match == nil || confirmed.Match.HasOpenDispute {
		t.Errorf("confirm snapshot = %+v", confirmed)
	}
	if _, err := f.svc.Confirm(ctx, f.member, detail.ID); err != nil {
		t.Fatalf("Confirm(retry) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[detail.ID].Revision; got != 4 {
		t.Errorf("revision after idempotent confirm = %d, want 4", got)
	}

	makePending := func() MatchDetail {
		t.Helper()
		created, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
		if err != nil {
			t.Fatalf("CreateGroupMatch() error = %v", err)
		}
		expectNoPublished(t, recorder)
		if _, err := f.svc.Join(ctx, f.member, created.ID, SideB); err != nil {
			t.Fatalf("Join() error = %v", err)
		}
		expectSingleSnapshot(t, recorder, StateOpen, 2)
		f.clock = f.clock.Add(MinFoosballDuration)
		if _, err := f.svc.SubmitResult(ctx, f.owner, created.ID, ResultInput{Final: []int{10, 7}}); err != nil {
			t.Fatalf("SubmitResult() error = %v", err)
		}
		expectSingleSnapshot(t, recorder, StatePending, 3)
		return created
	}

	// Dispute and resolve valid.
	disputedMatch := makePending()
	if _, err := f.svc.Dispute(ctx, f.member, disputedMatch.ID, DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	disputed := expectSingleSnapshot(t, recorder, StateDisputed, 4)
	if disputed.MatchID != disputedMatch.ID || disputed.Match == nil || !disputed.Match.HasOpenDispute {
		t.Errorf("dispute snapshot = %+v", disputed)
	}
	if _, err := f.svc.Dispute(ctx, f.member, disputedMatch.ID, DisputeInput{Reason: "again"}); err != nil {
		t.Fatalf("Dispute(retry) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[disputedMatch.ID].Revision; got != 4 {
		t.Errorf("revision after idempotent dispute = %d, want 4", got)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, disputedMatch.ID, ResolveInput{Resolution: "valid"}); err != nil {
		t.Fatalf("Resolve(valid) error = %v", err)
	}
	resolved := expectSingleSnapshot(t, recorder, StateValid, 5)
	if resolved.MatchID != disputedMatch.ID || resolved.Match == nil || resolved.Match.HasOpenDispute {
		t.Errorf("resolve snapshot = %+v", resolved)
	}
	if _, err := f.svc.Resolve(ctx, f.admin, disputedMatch.ID, ResolveInput{Resolution: "valid"}); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Resolve(retry) error = %v, want ErrConflict", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[disputedMatch.ID].Revision; got != 5 {
		t.Errorf("revision after resolved retry = %d, want 5", got)
	}

	// Dispute and resolve voided.
	voidMatch := makePending()
	if _, err := f.svc.Dispute(ctx, f.member, voidMatch.ID, DisputeInput{Reason: "wrong"}); err != nil {
		t.Fatalf("Dispute() error = %v", err)
	}
	expectSingleSnapshot(t, recorder, StateDisputed, 4)
	if _, err := f.svc.Resolve(ctx, f.admin, voidMatch.ID, ResolveInput{Resolution: "voided"}); err != nil {
		t.Fatalf("Resolve(voided) error = %v", err)
	}
	voided := expectSingleSnapshot(t, recorder, StateVoided, 5)
	if voided.MatchID != voidMatch.ID || voided.Match == nil || voided.Match.HasOpenDispute {
		t.Errorf("voided snapshot = %+v", voided)
	}

	// Edit pending score, then finalize valid.
	editMatch := makePending()
	edited, err := f.svc.Edit(ctx, f.admin, editMatch.ID, EditInput{Score: &ResultInput{Final: []int{7, 10}}})
	if err != nil || edited.State != StatePending || edited.Revision != 4 || edited.Score == nil || edited.Score.Final[0] != 7 {
		t.Fatalf("Edit(score) = %+v, %v", edited, err)
	}
	editSnapshot := expectSingleSnapshot(t, recorder, StatePending, 4)
	if editSnapshot.MatchID != editMatch.ID || editSnapshot.Match == nil || editSnapshot.Match.Score == nil || editSnapshot.Match.Score.Final[0] != 7 {
		t.Errorf("edit snapshot = %+v", editSnapshot)
	}
	invalidState := StateDisputed
	if _, err := f.svc.Edit(ctx, f.admin, editMatch.ID, EditInput{State: &invalidState}); !errors.Is(err, service.ErrValidation) {
		t.Errorf("Edit(invalid state) error = %v, want ErrValidation", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[editMatch.ID].Revision; got != 4 {
		t.Errorf("revision after invalid edit = %d, want 4", got)
	}
	validState := StateValid
	finalized, err := f.svc.Edit(ctx, f.admin, editMatch.ID, EditInput{State: &validState})
	if err != nil || finalized.State != StateValid || finalized.Revision != 5 {
		t.Fatalf("Edit(valid) = %+v, %v", finalized, err)
	}
	expectSingleSnapshot(t, recorder, StateValid, 5)
}

func TestLifecycleUpdatesPublishAndNoOpsDoNot(t *testing.T) {
	recorder := newTestBroker()
	f := newFixtureWithBroker(t, recorder)
	ctx := context.Background()

	openMatch, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(open) error = %v", err)
	}
	expectNoPublished(t, recorder)

	if err := f.svc.RemindOpenMatch(ctx, openMatch.ID, f.clock); err != nil {
		t.Fatalf("RemindOpenMatch() error = %v", err)
	}
	if len(f.store.reminders) != 1 || f.store.reminders[0] != openMatch.ID {
		t.Errorf("reminders = %v, want [%v]", f.store.reminders, openMatch.ID)
	}
	expectNoPublished(t, recorder)

	if err := f.svc.ExpireMatch(ctx, openMatch.ID, f.clock); err != nil {
		t.Fatalf("ExpireMatch() error = %v", err)
	}
	expired := expectSingleSnapshot(t, recorder, StateExpired, 2)
	if expired.MatchID != openMatch.ID || expired.Match == nil {
		t.Errorf("expired snapshot = %+v", expired)
	}
	if got := f.store.matches[openMatch.ID]; got.State != StateExpired || got.Revision != 2 {
		t.Errorf("expired stored match = %+v", got)
	}
	if err := f.svc.ExpireMatch(ctx, openMatch.ID, f.clock.Add(time.Minute)); err != nil {
		t.Fatalf("ExpireMatch(no-op) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[openMatch.ID].Revision; got != 2 {
		t.Errorf("revision after expire no-op = %d, want 2", got)
	}
	if err := f.svc.RemindOpenMatch(ctx, openMatch.ID, f.clock); err != nil {
		t.Fatalf("RemindOpenMatch(expired) error = %v", err)
	}
	if len(f.store.reminders) != 1 {
		t.Errorf("reminders after expired = %v, want 1", f.store.reminders)
	}
	if err := f.svc.ExpireMatch(ctx, uuid.New(), f.clock); err != nil {
		t.Fatalf("ExpireMatch(unknown) error = %v", err)
	}
	expectNoPublished(t, recorder)

	pendingMatch, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(pending) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if _, err := f.svc.Join(ctx, f.member, pendingMatch.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	expectSingleSnapshot(t, recorder, StateOpen, 2)
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, pendingMatch.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	expectSingleSnapshot(t, recorder, StatePending, 3)

	if err := f.svc.AutoValidateMatch(ctx, pendingMatch.ID, f.clock); err != nil {
		t.Fatalf("AutoValidateMatch() error = %v", err)
	}
	autoValid := expectSingleSnapshot(t, recorder, StateValid, 4)
	if autoValid.MatchID != pendingMatch.ID || autoValid.Match == nil || autoValid.Match.HasOpenDispute {
		t.Errorf("auto-valid snapshot = %+v", autoValid)
	}
	stored := f.store.matches[pendingMatch.ID]
	if stored.State != StateValid || stored.Revision != 4 || stored.ValidAt == nil {
		t.Errorf("auto-valid stored match = %+v", stored)
	}
	if len(f.store.jobs) != 2 || f.store.jobs[0] != "rating_apply" || f.store.jobs[1] != "engagement_match_valid" {
		t.Errorf("auto-valid jobs = %v, want [rating_apply engagement_match_valid]", f.store.jobs)
	}
	if err := f.svc.AutoValidateMatch(ctx, pendingMatch.ID, f.clock.Add(time.Minute)); err != nil {
		t.Fatalf("AutoValidateMatch(no-op) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[pendingMatch.ID].Revision; got != 4 {
		t.Errorf("revision after auto-validate no-op = %d, want 4", got)
	}

	stillOpen, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(still open) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if err := f.svc.AutoValidateMatch(ctx, stillOpen.ID, f.clock); err != nil {
		t.Fatalf("AutoValidateMatch(open) error = %v", err)
	}
	expectNoPublished(t, recorder)
	if got := f.store.matches[stillOpen.ID]; got.State != StateOpen || got.Revision != 1 {
		t.Errorf("open match after auto-validate = %+v", got)
	}
}

func TestCurrentGroupMembershipControlsViewJoinAndStream(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("Join(member) error = %v", err)
	}
	if _, err := f.svc.Get(ctx, f.member, detail.ID); err != nil {
		t.Fatalf("Get(member) error = %v", err)
	}
	stream, err := f.svc.SubscribeMatch(ctx, f.member, []byte("member-session"), detail.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(member) error = %v", err)
	}
	stream.Unsubscribe()

	if _, err := f.svc.Get(ctx, f.out, detail.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Get(outsider) error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Join(ctx, f.out, detail.ID, SideA); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Join(outsider) error = %v, want ErrNotFound", err)
	}

	// Removing the membership revokes view, join, and stream access even for
	// an existing participant.
	delete(f.store.memberships[f.group], f.member)
	if _, err := f.svc.Get(ctx, f.member, detail.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Get(former member) error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideA); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Join(former member) error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.SubscribeMatch(ctx, f.member, []byte("member-session"), detail.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeMatch(former member) error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Get(ctx, f.owner, detail.ID); err != nil {
		t.Errorf("Get(current member owner) error = %v, want nil", err)
	}
}

func TestRevalidateMatchStream(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	session := []byte("session")

	if err := f.svc.RevalidateMatchStream(ctx, f.owner, session, detail.ID); err != nil {
		t.Fatalf("Revalidate(owner) error = %v", err)
	}
	if err := f.svc.RevalidateMatchStream(ctx, f.member, session, detail.ID); err != nil {
		t.Fatalf("Revalidate(member) error = %v", err)
	}

	f.sessions.active = false
	if err := f.svc.RevalidateMatchStream(ctx, f.owner, session, detail.ID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("Revalidate(inactive session) error = %v, want ErrUnauthenticated", err)
	}
	f.sessions.active = true
	if err := f.svc.RevalidateMatchStream(ctx, f.out, session, detail.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Revalidate(outsider) error = %v, want ErrNotFound", err)
	}
	if err := f.svc.RevalidateMatchStream(ctx, uuid.Nil, session, detail.ID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("Revalidate(nil actor) error = %v, want ErrUnauthenticated", err)
	}
	if err := f.svc.RevalidateMatchStream(ctx, f.owner, nil, detail.ID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("Revalidate(empty session) error = %v, want ErrUnauthenticated", err)
	}
	if err := f.svc.RevalidateMatchStream(ctx, f.owner, session, uuid.New()); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Revalidate(unknown match) error = %v, want ErrNotFound", err)
	}

	delete(f.store.memberships[f.group], f.member)
	if err := f.svc.RevalidateMatchStream(ctx, f.member, session, detail.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Revalidate(former member) error = %v, want ErrNotFound", err)
	}
	f.store.memberships[f.group][f.member] = policy.Membership{UserID: f.member, GroupID: f.group, Role: policy.RoleMember}

	f.sessions.err = errors.New("session backend down")
	if err := f.svc.RevalidateMatchStream(ctx, f.owner, session, detail.ID); !errors.Is(err, f.sessions.err) {
		t.Errorf("Revalidate(session error) error = %v, want session error", err)
	}
	f.sessions.err = nil

	sessions := f.svc.sessions
	f.svc.sessions = nil
	if err := f.svc.RevalidateMatchStream(ctx, f.owner, session, detail.ID); !errors.Is(err, service.ErrUnavailable) {
		t.Errorf("Revalidate(nil session checker) error = %v, want ErrUnavailable", err)
	}
	f.svc.sessions = sessions

	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	if err := f.svc.RevalidateMatchStream(ctx, f.owner, session, detail.ID); err != nil {
		t.Errorf("Revalidate(pending) error = %v, want nil", err)
	}
	if _, err := f.svc.Confirm(ctx, f.member, detail.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if err := f.svc.RevalidateMatchStream(ctx, f.owner, session, detail.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("Revalidate(terminal) error = %v, want ErrConflict", err)
	}
}

func TestSnapshotFallbackWhenBuildFails(t *testing.T) {
	recorder := newTestBroker()
	f := newFixtureWithBroker(t, recorder)
	ctx := context.Background()

	detail, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.member, detail.ID, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	expectSingleSnapshot(t, recorder, StateOpen, 2)
	f.clock = f.clock.Add(MinFoosballDuration)

	f.store.listEventsErr = errors.New("events unavailable")
	if _, err := f.svc.SubmitResult(ctx, f.owner, detail.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	snapshot := expectSingleSnapshot(t, recorder, StatePending, 3)
	if snapshot.MatchID != detail.ID || snapshot.Match != nil {
		t.Errorf("fallback snapshot = %+v, want match nil with pending revision 3", snapshot)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal fallback snapshot: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"match":null`)) {
		t.Errorf("fallback JSON = %s, want match null", raw)
	}
}

func TestValidateScore(t *testing.T) {
	valid := []struct {
		name   string
		sport  string
		bestOf int
		input  ResultInput
	}{
		{name: "foosball bo1", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{10, 7}}},
		{name: "foosball bo1 deuce", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{12, 10}}},
		{name: "table tennis bo1", sport: SportTableTennis, bestOf: 1, input: ResultInput{Final: []int{11, 9}}},
		{name: "table tennis bo1 deuce", sport: SportTableTennis, bestOf: 1, input: ResultInput{Final: []int{15, 13}}},
		{name: "foosball bo3 sweep", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{2, 0}, Games: [][]int{{10, 5}, {10, 6}}, GamesPresent: true,
		}},
		{name: "foosball bo3 game three", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{2, 1}, Games: [][]int{{10, 8}, {8, 10}, {12, 10}}, GamesPresent: true,
		}},
		{name: "table tennis bo5", sport: SportTableTennis, bestOf: 5, input: ResultInput{
			Final: []int{1, 3}, Games: [][]int{{11, 8}, {9, 11}, {11, 13}, {5, 11}}, GamesPresent: true,
		}},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if _, err := validateScore(tc.sport, tc.bestOf, tc.input); err != nil {
				t.Errorf("validateScore() error = %v", err)
			}
		})
	}

	invalid := []struct {
		name   string
		sport  string
		bestOf int
		input  ResultInput
	}{
		{name: "bo1 below target", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{9, 7}}},
		{name: "bo1 lead one", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{10, 9}}},
		{name: "bo1 tie", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{10, 10}}},
		{name: "bo1 negative", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{-1, 10}}},
		{name: "bo1 wrong length", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{10}}},
		{name: "bo1 games present", sport: SportFoosball, bestOf: 1, input: ResultInput{Final: []int{10, 7}, GamesPresent: true}},
		{name: "bo1 table tennis target", sport: SportTableTennis, bestOf: 1, input: ResultInput{Final: []int{10, 5}}},
		{name: "bo3 missing games", sport: SportFoosball, bestOf: 3, input: ResultInput{Final: []int{2, 0}}},
		{name: "bo3 empty games", sport: SportFoosball, bestOf: 3, input: ResultInput{Final: []int{2, 0}, GamesPresent: true, Games: [][]int{}}},
		{name: "bo3 game target", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{2, 0}, Games: [][]int{{9, 5}, {10, 6}}, GamesPresent: true,
		}},
		{name: "bo3 game lead", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{2, 0}, Games: [][]int{{10, 9}, {10, 6}}, GamesPresent: true,
		}},
		{name: "bo3 game tie", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{2, 0}, Games: [][]int{{10, 10}, {10, 6}}, GamesPresent: true,
		}},
		{name: "bo3 extra game after decision", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{2, 1}, Games: [][]int{{10, 5}, {10, 6}, {10, 8}}, GamesPresent: true,
		}},
		{name: "bo3 too many wins", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{3, 0}, Games: [][]int{{10, 5}, {10, 6}, {10, 8}}, GamesPresent: true,
		}},
		{name: "bo3 final mismatch", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{1, 0}, Games: [][]int{{10, 5}, {10, 6}}, GamesPresent: true,
		}},
		{name: "bo3 undecided series", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{1, 1}, Games: [][]int{{10, 5}, {5, 10}}, GamesPresent: true,
		}},
		{name: "bo3 short game", sport: SportFoosball, bestOf: 3, input: ResultInput{
			Final: []int{2, 0}, Games: [][]int{{10}, {10, 6}}, GamesPresent: true,
		}},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if _, err := validateScore(tc.sport, tc.bestOf, tc.input); !errors.Is(err, service.ErrValidation) {
				t.Errorf("validateScore() error = %v, want ErrValidation", err)
			}
		})
	}
}
