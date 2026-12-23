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
	groups       map[uuid.UUID]GroupContext
	memberships  map[uuid.UUID]map[uuid.UUID]policy.Membership
	matches      map[uuid.UUID]Match
	participants map[uuid.UUID][]Participant
	events       map[uuid.UUID][]Event
	disputes     map[uuid.UUID][]Dispute
	tokens       map[string]uuid.UUID
	jobs         []string
	names        map[uuid.UUID]string
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		groups:       map[uuid.UUID]GroupContext{},
		memberships:  map[uuid.UUID]map[uuid.UUID]policy.Membership{},
		matches:      map[uuid.UUID]Match{},
		participants: map[uuid.UUID][]Participant{},
		events:       map[uuid.UUID][]Event{},
		disputes:     map[uuid.UUID][]Dispute{},
		tokens:       map[string]uuid.UUID{},
		names:        map[uuid.UUID]string{},
	}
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

func (f *fakeStore) CreateMatch(_ context.Context, match Match, creator Participant, event Event) error {
	if _, exists := f.tokens[match.ShareToken]; exists {
		return service.ErrConflict
	}
	f.matches[match.ID] = match
	f.tokens[match.ShareToken] = match.ID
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

func (f *fakeStore) GetMatchByShareToken(_ context.Context, shareToken string) (Match, error) {
	matchID, ok := f.tokens[shareToken]
	if !ok {
		return Match{}, service.ErrNotFound
	}
	return f.matches[matchID], nil
}

func (f *fakeStore) ListParticipants(_ context.Context, matchIDs []uuid.UUID) (map[uuid.UUID][]Participant, error) {
	result := make(map[uuid.UUID][]Participant, len(matchIDs))
	for _, matchID := range matchIDs {
		result[matchID] = append([]Participant(nil), f.participants[matchID]...)
	}
	return result, nil
}

func (f *fakeStore) ListEvents(_ context.Context, matchID uuid.UUID) ([]Event, error) {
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

func (f *fakeStore) RotateShareToken(_ context.Context, matchID uuid.UUID, token string) (string, error) {
	match, ok := f.matches[matchID]
	if !ok {
		return "", service.ErrNotFound
	}
	oldToken := match.ShareToken
	delete(f.tokens, oldToken)
	match.ShareToken = token
	f.matches[matchID] = match
	f.tokens[token] = matchID
	return oldToken, nil
}

func (f *fakeStore) JoinMatch(_ context.Context, input JoinInput) error {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return service.ErrNotFound
	}
	participants := f.participants[input.MatchID]
	for _, participant := range participants {
		if participant.UserID == input.UserID {
			return nil
		}
	}
	if match.State != StateOpen {
		return service.ErrConflict
	}
	count := 0
	for _, participant := range participants {
		if participant.Side == input.Side {
			count++
		}
	}
	if count >= slotCapacity(match.Format) {
		return service.ErrConflict
	}
	acceptedAt := input.AcceptedAt
	participants = append(participants, Participant{
		UserID:            input.UserID,
		Name:              f.names[input.UserID],
		Side:              input.Side,
		AcceptedAt:        &acceptedAt,
		GroupMemberAtPlay: match.GroupID != uuid.Nil,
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
	return nil
}

func (f *fakeStore) MarkResultPending(_ context.Context, input ResultTransition) error {
	match, ok := f.matches[input.MatchID]
	if !ok || match.State != StateOpen {
		return service.ErrConflict
	}
	match.State = StatePending
	score := input.Score
	match.Score = &score
	userID := input.UserID
	match.SubmittedBy = &userID
	submittedAt := input.SubmittedAt
	match.SubmittedAt = &submittedAt
	f.matches[input.MatchID] = match
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "submitted",
		ActorID:   &userID,
		Data:      json.RawMessage(`{}`),
		CreatedAt: input.SubmittedAt,
	})
	return nil
}

func (f *fakeStore) ListDisputes(_ context.Context, matchID uuid.UUID) ([]Dispute, error) {
	return append([]Dispute(nil), f.disputes[matchID]...), nil
}

func (f *fakeStore) ConfirmResult(_ context.Context, input ConfirmTransition) error {
	match, ok := f.matches[input.MatchID]
	if !ok || match.State != StatePending {
		return service.ErrConflict
	}
	match.State = StateValid
	confirmer := input.UserID
	match.ConfirmedBy = &confirmer
	confirmedAt := input.ConfirmedAt
	match.ConfirmedAt = &confirmedAt
	if match.ValidAt == nil {
		match.ValidAt = &confirmedAt
	}
	f.matches[input.MatchID] = match
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "confirmed",
		ActorID:   &confirmer,
		Data:      json.RawMessage(`{}`),
		CreatedAt: input.ConfirmedAt,
	})
	f.jobs = append(f.jobs, "engagement_confirmation")
	if !match.Friendly && !input.Friendly {
		f.jobs = append(f.jobs, "rating_apply")
	}
	return nil
}

func (f *fakeStore) CreateDispute(_ context.Context, input DisputeTransition) (Dispute, error) {
	match, ok := f.matches[input.MatchID]
	if !ok || match.State != StatePending {
		return Dispute{}, service.ErrConflict
	}
	for _, existing := range f.disputes[input.MatchID] {
		if existing.Status == DisputeStatusOpen {
			if existing.OpenedBy == input.UserID {
				return existing, nil
			}
			return Dispute{}, service.ErrConflict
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
	f.matches[input.MatchID] = match
	actor := input.UserID
	f.events[input.MatchID] = append(f.events[input.MatchID], Event{
		ID:        input.EventID,
		Type:      "disputed",
		ActorID:   &actor,
		Data:      json.RawMessage(`{}`),
		CreatedAt: input.CreatedAt,
	})
	return dispute, nil
}

func (f *fakeStore) ResolveMatch(_ context.Context, input ResolveTransition) error {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return service.ErrNotFound
	}
	if match.State != StateDisputed {
		return service.ErrConflict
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
	f.matches[input.MatchID] = match
	if target == StateValid {
		if !match.Friendly && !input.Friendly {
			f.jobs = append(f.jobs, "rating_apply")
		}
		f.jobs = append(f.jobs, "engagement_match_valid")
	}
	return nil
}

func (f *fakeStore) EditMatch(_ context.Context, input EditTransition) error {
	match, ok := f.matches[input.MatchID]
	if !ok {
		return service.ErrNotFound
	}
	if match.State != StatePending && match.State != StateDisputed {
		return service.ErrConflict
	}
	newState := match.State
	if input.State != nil {
		newState = *input.State
	}
	if newState == StatePending && match.State != StatePending {
		return service.ErrConflict
	}
	if newState != StatePending && newState != StateValid && newState != StateVoided {
		return service.ErrConflict
	}
	if newState != StateVoided && input.Score == nil && match.Score == nil {
		return service.ErrConflict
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
	f.matches[input.MatchID] = match
	if newState == StateValid {
		if !match.Friendly && !input.Friendly {
			f.jobs = append(f.jobs, "rating_apply")
		}
		f.jobs = append(f.jobs, "engagement_match_valid")
	}
	return nil
}

type fixture struct {
	svc    *Service
	store  *fakeStore
	clock  time.Time
	group  uuid.UUID
	owner  uuid.UUID
	admin  uuid.UUID
	member uuid.UUID
	out    uuid.UUID
	extra  uuid.UUID
}

var fixedNow = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store := newFakeStore()
	f := &fixture{
		store:  store,
		clock:  fixedNow,
		group:  uuid.New(),
		owner:  uuid.New(),
		admin:  uuid.New(),
		member: uuid.New(),
		out:    uuid.New(),
		extra:  uuid.New(),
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
	f.svc = NewService(store, policy.NewPolicyService(), groups.NewRules(), newMatchUpdateBroker(), "https://tabclash.party/", Timings{}, nil)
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
		detail.Sport != SportFoosball || detail.Format != FormatSingles || !detail.CreatedAt.Equal(f.clock) {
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
	if detail.Share.Token == "" || detail.Share.URL != "https://tabclash.party/m/"+detail.Share.Token {
		t.Errorf("share = %+v", detail.Share)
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

func TestSharePreviewAndRotate(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	groupMatch, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}
	preview, err := f.svc.Preview(ctx, groupMatch.Share.Token)
	if err != nil {
		t.Fatalf("Preview(group) error = %v", err)
	}
	if preview.Sport != SportFoosball || preview.Format != FormatSingles || preview.BestOf != 1 ||
		preview.State != StateOpen || preview.Group == nil || preview.Group.ID != f.group || preview.Group.Name != "Demo Group" {
		t.Errorf("group preview = %+v", preview)
	}
	if len(preview.Participants) != 1 || preview.Participants[0].UserID != f.owner || preview.Participants[0].Name != "Owner" || preview.Participants[0].Side != SideA {
		t.Errorf("preview participants = %+v", preview.Participants)
	}
	if len(preview.OpenSlots) != 1 || preview.OpenSlots[0] != SideB {
		t.Errorf("preview open slots = %v", preview.OpenSlots)
	}

	if _, err := f.svc.Preview(ctx, "missing-token"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Preview(missing) error = %v, want ErrNotFound", err)
	}

	// Share: participant or group member; outsider is hidden.
	shared, err := f.svc.Share(ctx, f.member, groupMatch.ID, false)
	if err != nil || shared.Token != groupMatch.Share.Token || shared.URL != groupMatch.Share.URL ||
		len(shared.OpenSlots) != 1 || shared.OpenSlots[0] != SideB {
		t.Fatalf("Share(member) = %+v, %v", shared, err)
	}
	if _, err := f.svc.Share(ctx, f.out, groupMatch.ID, false); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Share(outsider) error = %v, want ErrNotFound", err)
	}
	rotated, err := f.svc.Share(ctx, f.owner, groupMatch.ID, true)
	if err != nil || rotated.Token == "" || rotated.Token == groupMatch.Share.Token {
		t.Fatalf("Share(regenerate) = %+v, %v; want fresh token", rotated, err)
	}
	if _, err := f.svc.Preview(ctx, groupMatch.Share.Token); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("Preview(old token) error = %v, want ErrNotFound", err)
	}
	freshPreview, err := f.svc.Preview(ctx, rotated.Token)
	if err != nil || freshPreview.State != StateOpen {
		t.Errorf("Preview(rotated token) = %+v, %v", freshPreview, err)
	}
}

func TestJoinSharedMatch(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	groupMatch, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}

	if _, err := f.svc.Join(ctx, f.out, groupMatch.Share.Token, SideB); !errors.Is(err, service.ErrForbidden) {
		t.Errorf("outsider group join error = %v, want ErrForbidden", err)
	}
	if _, err := f.svc.Join(ctx, f.member, groupMatch.Share.Token, "C"); !errors.Is(err, service.ErrValidation) {
		t.Errorf("invalid side error = %v, want ErrValidation", err)
	}
	if _, err := f.svc.Join(ctx, f.member, "missing-token", SideB); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("missing token join error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Join(ctx, uuid.Nil, groupMatch.Share.Token, SideB); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("nil actor join error = %v, want ErrUnauthenticated", err)
	}

	f.clock = f.clock.Add(time.Minute)
	joined, err := f.svc.Join(ctx, f.member, groupMatch.Share.Token, SideB)
	if err != nil {
		t.Fatalf("Join(member) error = %v", err)
	}
	if len(joined.Participants) != 2 || len(joined.OpenSlots) != 0 {
		t.Fatalf("joined participants = %+v, open slots = %v", joined.Participants, joined.OpenSlots)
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

	// Joining again is idempotent, even with a different side.
	idempotent, err := f.svc.Join(ctx, f.member, groupMatch.Share.Token, SideA)
	if err != nil || len(idempotent.Participants) != 2 || len(idempotent.Events) != 2 {
		t.Errorf("idempotent join = %+v, %v", idempotent, err)
	}

	// Full match: another group member gets a conflict.
	if _, err := f.svc.Join(ctx, f.admin, groupMatch.Share.Token, SideA); !errors.Is(err, service.ErrConflict) {
		t.Errorf("full match join error = %v, want ErrConflict", err)
	}

	// Non-open match: submitting fills the match and moves it to pending.
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, groupMatch.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	if _, err := f.svc.Join(ctx, f.admin, groupMatch.Share.Token, SideA); !errors.Is(err, service.ErrConflict) {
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
		detail, err = f.svc.Join(ctx, f.member, detail.Share.Token, SideB)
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
	if stored.State != StatePending || stored.Score == nil || len(stored.Score.Final) != 2 || stored.Score.Final[0] != 10 ||
		stored.Score.Final[1] != 7 || stored.Score.Games != nil || stored.SubmittedBy == nil || *stored.SubmittedBy != f.owner ||
		stored.SubmittedAt == nil || !stored.SubmittedAt.Equal(f.clock) {
		t.Errorf("stored match = %+v", stored)
	}
	if events := f.store.events[full.ID]; len(events) != 3 || events[2].Type != "submitted" {
		t.Errorf("events = %+v", events)
	}

	// Idempotent retry: same submitter and score returns the same response and
	// does not append another event.
	retry, err := f.svc.SubmitResult(ctx, f.owner, full.ID, ResultInput{Final: []int{10, 7}})
	if err != nil || retry.Match != response.Match || retry.Preview != nil {
		t.Errorf("idempotent retry = %+v, %v; want %+v", retry, err, response)
	}
	if events := f.store.events[full.ID]; len(events) != 3 {
		t.Errorf("events after retry = %d, want 3", len(events))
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

func expectUpdate(t *testing.T, updates <-chan Update, wantMatch uuid.UUID, wantState string) Update {
	t.Helper()
	select {
	case update, ok := <-updates:
		if !ok {
			t.Fatal("update stream closed, want update")
		}
		if update.MatchID != wantMatch || update.State != wantState {
			t.Errorf("update = %+v, want match %v state %q", update, wantMatch, wantState)
		}
		return update
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for update state %q", wantState)
		return Update{}
	}
}

func expectNoUpdate(t *testing.T, updates <-chan Update) {
	t.Helper()
	select {
	case update := <-updates:
		t.Errorf("unexpected update: %+v", update)
	default:
	}
}

func expectClosed(t *testing.T, updates <-chan Update) {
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

func TestLiveMatchUpdates(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	groupMatch, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch() error = %v", err)
	}

	matchUpdates, unsubscribeMatch, err := f.svc.SubscribeMatch(ctx, f.member, groupMatch.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(member) error = %v", err)
	}
	defer unsubscribeMatch()
	publicUpdates, unsubscribePublic, err := f.svc.SubscribeShare(ctx, groupMatch.Share.Token)
	if err != nil {
		t.Fatalf("SubscribeShare() error = %v", err)
	}
	defer unsubscribePublic()

	if _, _, err := f.svc.SubscribeMatch(ctx, f.out, groupMatch.ID); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeMatch(outsider) error = %v, want ErrNotFound", err)
	}
	if _, _, err := f.svc.SubscribeMatch(ctx, uuid.Nil, groupMatch.ID); !errors.Is(err, service.ErrUnauthenticated) {
		t.Errorf("SubscribeMatch(nil actor) error = %v, want ErrUnauthenticated", err)
	}
	if _, _, err := f.svc.SubscribeMatch(ctx, f.owner, uuid.New()); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeMatch(unknown match) error = %v, want ErrNotFound", err)
	}
	if _, _, err := f.svc.SubscribeShare(ctx, "missing-token"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeShare(missing) error = %v, want ErrNotFound", err)
	}
	if _, _, err := f.svc.SubscribeShare(ctx, "   "); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeShare(blank) error = %v, want ErrNotFound", err)
	}

	// Join publishes an update after commit to both match and public streams.
	f.clock = f.clock.Add(time.Minute)
	if _, err := f.svc.Join(ctx, f.member, groupMatch.Share.Token, SideB); err != nil {
		t.Fatalf("Join() error = %v", err)
	}
	expectUpdate(t, matchUpdates, groupMatch.ID, StateOpen)
	expectUpdate(t, publicUpdates, groupMatch.ID, StateOpen)
	expectNoUpdate(t, matchUpdates)
	expectNoUpdate(t, publicUpdates)

	// Rotating the share link while open publishes the update, closes the old
	// public stream, rejects the old token, and keeps the new token live.
	rotated, err := f.svc.Share(ctx, f.owner, groupMatch.ID, true)
	if err != nil {
		t.Fatalf("Share(regenerate) error = %v", err)
	}
	expectUpdate(t, matchUpdates, groupMatch.ID, StateOpen)
	expectUpdate(t, publicUpdates, groupMatch.ID, StateOpen)
	expectClosed(t, publicUpdates)
	if _, _, err := f.svc.SubscribeShare(ctx, groupMatch.Share.Token); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("SubscribeShare(old token) error = %v, want ErrNotFound", err)
	}
	newPublicUpdates, unsubscribeNewPublic, err := f.svc.SubscribeShare(ctx, rotated.Token)
	if err != nil {
		t.Fatalf("SubscribeShare(new token) error = %v", err)
	}
	defer unsubscribeNewPublic()

	// Result submission publishes a terminal score_submitted update and closes
	// every stream; idempotent retry does not reopen or publish again.
	f.clock = f.clock.Add(MinFoosballDuration)
	if _, err := f.svc.SubmitResult(ctx, f.owner, groupMatch.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult() error = %v", err)
	}
	for name, updates := range map[string]<-chan Update{"match": matchUpdates, "public": newPublicUpdates} {
		update := expectUpdate(t, updates, groupMatch.ID, StatePending)
		if update.Status != UpdateStatusScoreSubmitted {
			t.Errorf("%s terminal update status = %q, want %q", name, update.Status, UpdateStatusScoreSubmitted)
		}
		expectClosed(t, updates)
	}
	if _, err := f.svc.SubmitResult(ctx, f.owner, groupMatch.ID, ResultInput{Final: []int{10, 7}}); err != nil {
		t.Fatalf("SubmitResult(retry) error = %v", err)
	}
	if _, _, err := f.svc.SubscribeMatch(ctx, f.member, groupMatch.ID); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeMatch(pending) error = %v, want ErrConflict", err)
	}
	if _, _, err := f.svc.SubscribeShare(ctx, rotated.Token); !errors.Is(err, service.ErrConflict) {
		t.Errorf("SubscribeShare(pending) error = %v, want ErrConflict", err)
	}

	// A fresh open match stream closes on shutdown, and new subscriptions are
	// unavailable afterward.
	second, err := f.svc.CreateGroupMatch(ctx, f.owner, f.group, CreateInput{Sport: SportFoosball, Format: FormatSingles})
	if err != nil {
		t.Fatalf("CreateGroupMatch(second) error = %v", err)
	}
	openUpdates, unsubscribeOpen, err := f.svc.SubscribeMatch(ctx, f.member, second.ID)
	if err != nil {
		t.Fatalf("SubscribeMatch(second) error = %v", err)
	}
	defer unsubscribeOpen()
	f.svc.Shutdown()
	expectClosed(t, openUpdates)
	if _, _, err := f.svc.SubscribeMatch(ctx, f.member, second.ID); !errors.Is(err, service.ErrUnavailable) {
		t.Errorf("SubscribeMatch(after shutdown) error = %v, want ErrUnavailable", err)
	}
}

func TestUpdateBrokerCoalescesSlowSubscriber(t *testing.T) {
	broker := newMatchUpdateBroker()
	matchID := uuid.New()
	live, unsubscribe, err := broker.SubscribeMatch(matchID, uuid.New())
	if err != nil {
		t.Fatalf("subscribeMatch() error = %v", err)
	}
	defer unsubscribe()
	for index := 0; index < streamBufferSize; index++ {
		broker.Publish(matchID, StateOpen, "")
	}
	broker.Publish(matchID, StatePending, UpdateStatusScoreSubmitted)
	received := 0
	var updates []Update
	for {
		select {
		case update, ok := <-live:
			if !ok {
				t.Fatal("live subscription closed unexpectedly")
			}
			updates = append(updates, update)
			received++
			if received > streamBufferSize {
				t.Fatalf("received %d buffered updates, want at most %d", received, streamBufferSize)
			}
			if len(live) == 0 {
				if received != streamBufferSize {
					t.Errorf("received %d buffered updates, want %d", received, streamBufferSize)
				}
				last := updates[len(updates)-1]
				if last.State != StatePending || last.Status != UpdateStatusScoreSubmitted {
					t.Errorf("latest buffered update = %+v", last)
				}
				broker.CloseMatch(matchID)
				if _, ok := <-live; ok {
					t.Error("live subscription stayed open after closeMatch")
				}
				return
			}
		default:
			t.Fatalf("expected buffered updates, received %d", received)
		}
	}
}

func TestMatchUpdateBrokerLimits(t *testing.T) {
	t.Run("per-match cap", func(t *testing.T) {
		broker := newMatchUpdateBroker()
		matchID := uuid.New()
		for index := 0; index < maxMatchStreamSubs; index++ {
			_, unsubscribe, err := broker.SubscribeMatch(matchID, uuid.New())
			if err != nil {
				t.Fatalf("subscribeMatch(%d) error = %v", index, err)
			}
			defer unsubscribe()
		}
		if _, _, err := broker.SubscribeMatch(matchID, uuid.New()); !errors.Is(err, service.ErrUnavailable) {
			t.Errorf("subscribeMatch beyond cap error = %v, want ErrUnavailable", err)
		}
		if _, _, err := broker.SubscribeToken(matchID, "share-token"); !errors.Is(err, service.ErrUnavailable) {
			t.Errorf("subscribeToken beyond cap error = %v, want ErrUnavailable", err)
		}
		broker.CloseAll()
	})

	t.Run("per-user cap", func(t *testing.T) {
		broker := newMatchUpdateBroker()
		userID := uuid.New()
		var unsubscribes []func()
		for index := 0; index < maxUserStreamSubs; index++ {
			_, unsubscribe, err := broker.SubscribeMatch(uuid.New(), userID)
			if err != nil {
				t.Fatalf("subscribeMatch(%d) error = %v", index, err)
			}
			unsubscribes = append(unsubscribes, unsubscribe)
		}
		if _, _, err := broker.SubscribeMatch(uuid.New(), userID); !errors.Is(err, service.ErrUnavailable) {
			t.Errorf("subscribeMatch beyond user cap error = %v, want ErrUnavailable", err)
		}
		unsubscribes[0]()
		_, unsubscribe, err := broker.SubscribeMatch(uuid.New(), userID)
		if err != nil {
			t.Errorf("subscribeMatch after release error = %v", err)
			return
		}
		unsubscribe()
		broker.CloseAll()
	})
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
