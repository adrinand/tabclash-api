package matches

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

// Store persists matches, participants, disputes, events, and transactional
// job enqueues.
type Store interface {
	GetGroupContext(ctx context.Context, groupID uuid.UUID) (GroupContext, error)
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
	ListGroupManagers(ctx context.Context, groupID uuid.UUID) ([]policy.Manager, error)
	CreateMatch(ctx context.Context, match Match, creator Participant, event Event) error
	GetMatch(ctx context.Context, matchID uuid.UUID) (Match, error)
	ListParticipants(ctx context.Context, matchIDs []uuid.UUID) (map[uuid.UUID][]Participant, error)
	ListEvents(ctx context.Context, matchID uuid.UUID) ([]Event, error)
	ListDisputes(ctx context.Context, matchID uuid.UUID) ([]Dispute, error)
	ListGroupMatches(ctx context.Context, groupID uuid.UUID, query ListQuery) ([]Match, error)
	ListUserMatches(ctx context.Context, userID uuid.UUID, query ListQuery) ([]Match, error)
	JoinMatch(ctx context.Context, input JoinInput) (MutationResult, error)
	MarkResultPending(ctx context.Context, input ResultTransition) (MutationResult, error)
	ConfirmResult(ctx context.Context, input ConfirmTransition) (MutationResult, error)
	CreateDispute(ctx context.Context, input DisputeTransition) (Dispute, MutationResult, error)
	ResolveMatch(ctx context.Context, input ResolveTransition) (MutationResult, error)
	EditMatch(ctx context.Context, input EditTransition) (MutationResult, error)
	RemindOpenMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error
	ExpireMatch(ctx context.Context, matchID uuid.UUID, now time.Time) (MutationResult, error)
	AutoValidateMatch(ctx context.Context, matchID uuid.UUID, now time.Time) (MutationResult, error)
}

// StreamMetadata identifies one authenticated match stream subscriber for
// revocation and per-user caps.
type StreamMetadata struct {
	MatchID   uuid.UUID
	GroupID   uuid.UUID
	UserID    uuid.UUID
	SessionID []byte
}

// UpdateBroker fans out compact match snapshots to local SSE subscribers and
// accepts snapshots published by any API replica.
type UpdateBroker interface {
	SubscribeMatch(ctx context.Context, meta StreamMetadata) (<-chan StreamUpdate, func(), error)
	Publish(ctx context.Context, snapshot Snapshot)
	CloseAll()
}

// SessionChecker verifies that a stream's session is still active during
// periodic revalidation.
type SessionChecker interface {
	SessionActive(ctx context.Context, sessionID []byte) (bool, error)
}

// HeadToHeadProvider supplies the participant's private match rivalry snippet
// when the engagement stack is wired in.
type HeadToHeadProvider interface {
	MatchHeadToHead(ctx context.Context, actorID, matchID uuid.UUID) (*HeadToHeadSnippet, error)
}

// PolicyService is the authorization behavior consumed by match services.
type PolicyService interface {
	CanCreateMatch(actorID, groupID uuid.UUID, membership *policy.Membership, creationPolicy policy.MatchCreationPolicy) policy.Decision
	CanViewGroup(actorID, groupID uuid.UUID, membership *policy.Membership) policy.Decision
	CanViewMatch(actorID uuid.UUID, match policy.Match, membership *policy.Membership) policy.Decision
	CanJoinMatch(actor policy.Actor, match policy.Match, membership *policy.Membership) policy.Decision
	CanSubmitResult(actorID uuid.UUID, match policy.Match) policy.Decision
	CanConfirmResult(actorID uuid.UUID, match policy.Match) policy.Decision
	CanDisputeResult(actorID uuid.UUID, match policy.Match) policy.Decision
	CanResolveMatch(actor policy.Actor, match policy.Match, membership *policy.Membership, managers []policy.Manager) policy.Decision
	CanEditMatch(actor policy.Actor, match policy.Match, membership *policy.Membership, managers []policy.Manager) policy.Decision
}

// GroupRules is the group-settings behavior consumed by match creation.
type GroupRules interface {
	NormalizeSettings(settings groups.GroupSettings) groups.GroupSettings
	ValidateBestOf(sport string, value int) error
}

// Service implements match lobby, join, verification and admin resolution
// behavior.
type Service struct {
	store          Store
	policy         PolicyService
	groupRules     GroupRules
	broker         UpdateBroker
	sessions       SessionChecker
	now            func() time.Time
	reminderAfter  time.Duration
	expiryAfter    time.Duration
	autoValidAfter time.Duration
	headToHead     HeadToHeadProvider
}

// NewService constructs a Service with its dependencies.
func NewService(store Store, policyService PolicyService, groupRules GroupRules, broker UpdateBroker, sessions SessionChecker, timings Timings, headToHead HeadToHeadProvider) *Service {
	if timings.ReminderAfter <= 0 {
		timings.ReminderAfter = DefaultReminderAfter
	}
	if timings.ExpiryAfter <= 0 {
		timings.ExpiryAfter = DefaultExpiryAfter
	}
	if timings.AutoValidateAfter <= 0 {
		timings.AutoValidateAfter = DefaultAutoValidateAfter
	}
	return &Service{
		store:          store,
		policy:         policyService,
		groupRules:     groupRules,
		broker:         broker,
		sessions:       sessions,
		now:            time.Now,
		reminderAfter:  timings.ReminderAfter,
		expiryAfter:    timings.ExpiryAfter,
		autoValidAfter: timings.AutoValidateAfter,
		headToHead:     headToHead,
	}
}

// CreateGroupMatch creates an open lobby in a group with the creator on Team A.
func (s *Service) CreateGroupMatch(ctx context.Context, actorID, groupID uuid.UUID, input CreateInput) (MatchDetail, error) {
	if actorID == uuid.Nil {
		return MatchDetail{}, service.ErrUnauthenticated
	}
	membership, ok, err := s.store.GetMembership(ctx, groupID, actorID)
	if err != nil {
		return MatchDetail{}, err
	}
	if !ok {
		return MatchDetail{}, service.ErrNotFound
	}
	group, err := s.store.GetGroupContext(ctx, groupID)
	if err != nil {
		return MatchDetail{}, err
	}
	settings := s.groupRules.NormalizeSettings(group.Settings)
	if err := service.PolicyError(s.policy.CanCreateMatch(actorID, groupID, &membership, policy.MatchCreationPolicy(settings.MatchCreation))); err != nil {
		return MatchDetail{}, err
	}
	bestOf, err := s.resolveBestOf(input.Sport, input.Format, input.BestOf, &settings)
	if err != nil {
		return MatchDetail{}, err
	}
	return s.createMatch(ctx, actorID, groupID, input.Sport, input.Format, bestOf, input.Friendly)
}

func (s *Service) createMatch(ctx context.Context, actorID, groupID uuid.UUID, sport, format string, bestOf int, friendly bool) (MatchDetail, error) {
	matchID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	now := s.now().UTC()
	creator := actorID
	match := Match{
		ID:         matchID,
		GroupID:    groupID,
		CreatedBy:  actorID,
		Sport:      sport,
		Format:     format,
		State:      StateOpen,
		BestOf:     bestOf,
		Friendly:   friendly,
		Revision:   1,
		CreatedAt:  now,
		ReminderAt: now.Add(s.reminderAfter),
		ExpiryAt:   now.Add(s.expiryAfter),
	}
	participant := Participant{UserID: actorID, Side: SideA, AcceptedAt: &now}
	event := Event{ID: eventID, Type: "created", ActorID: &creator, Data: json.RawMessage(`{"friendly":false}`), CreatedAt: now}
	if friendly {
		event.Data = json.RawMessage(`{"friendly":true}`)
	}
	if err := s.store.CreateMatch(ctx, match, participant, event); err != nil {
		return MatchDetail{}, err
	}
	return s.loadDetail(ctx, matchID, actorID)
}

// ListGroupMatches lists a group's matches with filters and cursor pagination.
func (s *Service) ListGroupMatches(ctx context.Context, actorID, groupID uuid.UUID, params ListParams) (MatchPage, error) {
	if actorID == uuid.Nil {
		return MatchPage{}, service.ErrUnauthenticated
	}
	membership, ok, err := s.store.GetMembership(ctx, groupID, actorID)
	if err != nil {
		return MatchPage{}, err
	}
	if !ok {
		return MatchPage{}, service.ErrNotFound
	}
	if err := service.PolicyError(s.policy.CanViewGroup(actorID, groupID, &membership)); err != nil {
		return MatchPage{}, err
	}
	query, limit, err := s.listQuery(params, true)
	if err != nil {
		return MatchPage{}, err
	}
	rows, err := s.store.ListGroupMatches(ctx, groupID, query)
	if err != nil {
		return MatchPage{}, err
	}
	return s.buildPage(ctx, rows, limit)
}

// ListMyMatches lists every group match the caller participated in with cursor
// pagination.
func (s *Service) ListMyMatches(ctx context.Context, actorID uuid.UUID, params ListParams) (MatchPage, error) {
	if actorID == uuid.Nil {
		return MatchPage{}, service.ErrUnauthenticated
	}
	query, limit, err := s.listQuery(params, false)
	if err != nil {
		return MatchPage{}, err
	}
	rows, err := s.store.ListUserMatches(ctx, actorID, query)
	if err != nil {
		return MatchPage{}, err
	}
	return s.buildPage(ctx, rows, limit)
}

func (s *Service) listQuery(params ListParams, withFilters bool) (ListQuery, int, error) {
	limit, err := normalizeListLimit(params.Limit)
	if err != nil {
		return ListQuery{}, 0, err
	}
	if withFilters {
		if err := validateListFilters(params); err != nil {
			return ListQuery{}, 0, err
		}
	}
	query := ListQuery{Limit: limit + 1}
	if withFilters {
		query.Sport = params.Sport
		query.Format = params.Format
		query.State = params.State
		query.Player = params.Player
	}
	if strings.TrimSpace(params.Cursor) != "" {
		cursorTime, cursorID, err := decodeCursor(params.Cursor)
		if err != nil {
			return ListQuery{}, 0, err
		}
		query.CursorTime = &cursorTime
		query.CursorID = &cursorID
	}
	return query, limit, nil
}

func (s *Service) buildPage(ctx context.Context, rows []Match, limit int) (MatchPage, error) {
	page := MatchPage{Matches: make([]Match, 0, len(rows))}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	if len(rows) == 0 {
		return page, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, match := range rows {
		ids = append(ids, match.ID)
	}
	participants, err := s.store.ListParticipants(ctx, ids)
	if err != nil {
		return MatchPage{}, err
	}
	for _, match := range rows {
		items := participants[match.ID]
		if items == nil {
			items = make([]Participant, 0)
		}
		match.Participants = items
		match.OpenSlots = computeOpenSlots(match.Format, items)
		page.Matches = append(page.Matches, match)
	}
	if hasMore {
		next := encodeCursor(page.Matches[len(page.Matches)-1])
		page.NextCursor = &next
	}
	return page, nil
}

// Get returns a match detail with event timeline and optional private data.
func (s *Service) Get(ctx context.Context, actorID, matchID uuid.UUID) (MatchDetail, error) {
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return MatchDetail{}, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return MatchDetail{}, err
	}
	if err := service.PolicyError(s.policy.CanViewMatch(actorID, toPolicyMatch(match), membership)); err != nil {
		return MatchDetail{}, err
	}
	return s.detailFrom(ctx, match, actorID)
}

// Join claims an open slot directly by match id. Only current group members
// may join; joining is acceptance and idempotent for an existing participant.
func (s *Service) Join(ctx context.Context, actorID, matchID uuid.UUID, side string) (MatchDetail, error) {
	if actorID == uuid.Nil {
		return MatchDetail{}, service.ErrUnauthenticated
	}
	if side != SideA && side != SideB {
		return MatchDetail{}, service.ErrValidation
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return MatchDetail{}, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return MatchDetail{}, err
	}
	if err := service.PolicyError(s.policy.CanJoinMatch(policy.Actor{UserID: actorID}, toPolicyMatch(match), membership)); err != nil {
		return MatchDetail{}, err
	}
	if policy.IsParticipant(toPolicyMatch(match), actorID) {
		return s.detailFrom(ctx, match, actorID)
	}
	if match.State != StateOpen {
		return MatchDetail{}, service.ErrConflict
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	result, err := s.store.JoinMatch(ctx, JoinInput{
		MatchID:    match.ID,
		UserID:     actorID,
		Side:       side,
		AcceptedAt: s.now().UTC(),
		EventID:    eventID,
	})
	if err != nil {
		return MatchDetail{}, err
	}
	if result.Changed {
		s.publishSnapshot(ctx, match.ID, result.State, result.Revision)
	}
	return s.loadDetail(ctx, match.ID, actorID)
}

// SubmitResult validates a result from any participant, enforcing the global
// minimum duration since the latest join before moving the match to pending.
func (s *Service) SubmitResult(ctx context.Context, actorID, matchID uuid.UUID, input ResultInput) (ResultResponse, error) {
	if actorID == uuid.Nil {
		return ResultResponse{}, service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return ResultResponse{}, err
	}
	if err := service.PolicyError(s.policy.CanSubmitResult(actorID, toPolicyMatch(match))); err != nil {
		return ResultResponse{}, err
	}
	score, err := validateScore(match.Sport, match.BestOf, input)
	if err != nil {
		return ResultResponse{}, err
	}

	pendingResponse := ResultResponse{Match: ResultMatch{ID: match.ID, State: StatePending}}
	if match.State == StatePending {
		if match.SubmittedBy != nil && *match.SubmittedBy == actorID && scoresEqual(match.Score, &score) {
			return pendingResponse, nil
		}
		return ResultResponse{}, service.ErrConflict
	}
	if match.State != StateOpen {
		return ResultResponse{}, service.ErrConflict
	}
	if len(match.OpenSlots) > 0 {
		return ResultResponse{}, service.ErrConflict
	}
	now := s.now().UTC()
	if err := validateMinimumDuration(match, now); err != nil {
		return ResultResponse{}, err
	}

	eventID, err := uuid.NewV7()
	if err != nil {
		return ResultResponse{}, err
	}
	result, err := s.store.MarkResultPending(ctx, ResultTransition{
		MatchID:                match.ID,
		UserID:                 actorID,
		Score:                  score,
		SubmittedAt:            now,
		EventID:                eventID,
		AutoValidateAt:         now.Add(s.autoValidAfter),
		NotificationRecipients: opposingParticipants(match, actorID),
	})
	if err != nil {
		if errors.Is(err, service.ErrConflict) {
			latest, loadErr := s.loadMatch(ctx, matchID)
			if loadErr == nil && latest.State == StatePending &&
				latest.SubmittedBy != nil && *latest.SubmittedBy == actorID &&
				scoresEqual(latest.Score, &score) {
				return pendingResponse, nil
			}
		}
		return ResultResponse{}, err
	}
	if result.Changed {
		s.publishSnapshot(ctx, match.ID, result.State, result.Revision)
	}
	return pendingResponse, nil
}

func validateMinimumDuration(match Match, now time.Time) error {
	latest := match.CreatedAt
	for _, participant := range match.Participants {
		if participant.AcceptedAt != nil && participant.AcceptedAt.After(latest) {
			latest = *participant.AcceptedAt
		}
	}
	required := MinFoosballDuration
	if match.Sport == SportTableTennis {
		required = MinTableTennisDuration
	}
	if now.Sub(latest) < required {
		return service.ErrMatchTooShort
	}
	return nil
}

// Confirm marks a pending result valid. Only an opposing participant may
// confirm; explicit confirmation is the only path that awards verifier credit.
func (s *Service) Confirm(ctx context.Context, actorID, matchID uuid.UUID) (ResultResponse, error) {
	if actorID == uuid.Nil {
		return ResultResponse{}, service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return ResultResponse{}, err
	}
	if err := service.PolicyError(s.policy.CanConfirmResult(actorID, toPolicyMatch(match))); err != nil {
		return ResultResponse{}, err
	}
	if match.State == StateValid {
		if match.ConfirmedBy != nil && *match.ConfirmedBy == actorID {
			return ResultResponse{Match: ResultMatch{ID: match.ID, State: StateValid}}, nil
		}
		return ResultResponse{}, service.ErrConflict
	}
	if match.State != StatePending {
		return ResultResponse{}, service.ErrConflict
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return ResultResponse{}, err
	}
	result, err := s.store.ConfirmResult(ctx, ConfirmTransition{
		MatchID:                match.ID,
		UserID:                 actorID,
		ConfirmedAt:            s.now().UTC(),
		EventID:                eventID,
		Friendly:               match.Friendly,
		NotificationRecipients: participantsExcept(match, actorID),
	})
	if err != nil {
		if errors.Is(err, service.ErrConflict) {
			latest, loadErr := s.loadMatch(ctx, matchID)
			if loadErr == nil && latest.State == StateValid && latest.ConfirmedBy != nil && *latest.ConfirmedBy == actorID {
				return ResultResponse{Match: ResultMatch{ID: latest.ID, State: StateValid}}, nil
			}
		}
		return ResultResponse{}, err
	}
	if result.Changed {
		s.publishSnapshot(ctx, match.ID, result.State, result.Revision)
	}
	return ResultResponse{Match: ResultMatch{ID: match.ID, State: StateValid}}, nil
}

// Dispute moves a pending result into the disputed state so a group
// owner/admin can resolve the score or void it. Agreed results are immutable.
func (s *Service) Dispute(ctx context.Context, actorID, matchID uuid.UUID, input DisputeInput) (DisputeResponse, error) {
	if actorID == uuid.Nil {
		return DisputeResponse{}, service.ErrUnauthenticated
	}
	reason := strings.TrimSpace(input.Reason)
	if utf8.RuneCountInString(reason) > 500 {
		return DisputeResponse{}, fmt.Errorf("%w: reason must be at most 500 characters", service.ErrValidation)
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return DisputeResponse{}, err
	}
	if err := service.PolicyError(s.policy.CanDisputeResult(actorID, toPolicyMatch(match))); err != nil {
		return DisputeResponse{}, err
	}
	if match.State == StateDisputed {
		disputes, err := s.store.ListDisputes(ctx, match.ID)
		if err != nil {
			return DisputeResponse{}, err
		}
		for _, dispute := range disputes {
			if dispute.Status == DisputeStatusOpen && dispute.OpenedBy == actorID {
				return DisputeResponse{
					Match:   ResultMatch{ID: match.ID, State: StateDisputed},
					Dispute: dispute,
				}, nil
			}
		}
		return DisputeResponse{}, service.ErrConflict
	}
	if match.State != StatePending {
		return DisputeResponse{}, service.ErrConflict
	}
	managers, err := s.managersFor(ctx, match)
	if err != nil {
		return DisputeResponse{}, err
	}
	disputeID, err := uuid.NewV7()
	if err != nil {
		return DisputeResponse{}, err
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return DisputeResponse{}, err
	}
	dispute, result, err := s.store.CreateDispute(ctx, DisputeTransition{
		MatchID:                match.ID,
		UserID:                 actorID,
		Reason:                 reason,
		CreatedAt:              s.now().UTC(),
		EventID:                eventID,
		DisputeID:              disputeID,
		NotificationRecipients: s.disputeNotificationRecipients(match, managers, actorID),
	})
	if err != nil {
		return DisputeResponse{}, err
	}
	if result.Changed {
		s.publishSnapshot(ctx, match.ID, result.State, result.Revision)
	}
	return DisputeResponse{
		Match:   ResultMatch{ID: match.ID, State: StateDisputed},
		Dispute: dispute,
	}, nil
}

// Resolve agrees or voids a disputed match and closes its open dispute. Only
// the group owner/admin may resolve; the resolved match is immutable.
func (s *Service) Resolve(ctx context.Context, actorID, matchID uuid.UUID, input ResolveInput) (ResultResponse, error) {
	if actorID == uuid.Nil {
		return ResultResponse{}, service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return ResultResponse{}, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return ResultResponse{}, err
	}
	managers, err := s.managersFor(ctx, match)
	if err != nil {
		return ResultResponse{}, err
	}
	if err := service.PolicyError(s.policy.CanResolveMatch(policy.Actor{UserID: actorID}, toPolicyMatch(match), membership, managers)); err != nil {
		return ResultResponse{}, err
	}
	resolution := normalizeResolution(input.Resolution)
	if resolution != DisputeResolutionValid && resolution != DisputeResolutionVoided {
		return ResultResponse{}, fmt.Errorf("%w: resolution must be valid or voided", service.ErrValidation)
	}
	if match.State != StateDisputed {
		return ResultResponse{}, service.ErrConflict
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return ResultResponse{}, err
	}
	auditID, err := uuid.NewV7()
	if err != nil {
		return ResultResponse{}, err
	}
	result, err := s.store.ResolveMatch(ctx, ResolveTransition{
		MatchID:                match.ID,
		ActorID:                actorID,
		Resolution:             resolution,
		Now:                    s.now().UTC(),
		EventID:                eventID,
		AuditID:                auditID,
		Friendly:               match.Friendly,
		NotificationRecipients: participantsExcept(match, actorID),
	})
	if err != nil {
		return ResultResponse{}, err
	}
	targetState := StateVoided
	if resolution == DisputeResolutionValid {
		targetState = StateValid
	}
	if result.Changed {
		s.publishSnapshot(ctx, match.ID, result.State, result.Revision)
	}
	return ResultResponse{Match: ResultMatch{ID: match.ID, State: targetState}}, nil
}

// Edit lets a group owner/admin correct a pending/disputed result and optionally
// finalize it; agreed matches are immutable.
func (s *Service) Edit(ctx context.Context, actorID, matchID uuid.UUID, input EditInput) (MatchDetail, error) {
	if actorID == uuid.Nil {
		return MatchDetail{}, service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return MatchDetail{}, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return MatchDetail{}, err
	}
	managers, err := s.managersFor(ctx, match)
	if err != nil {
		return MatchDetail{}, err
	}
	if err := service.PolicyError(s.policy.CanEditMatch(policy.Actor{UserID: actorID}, toPolicyMatch(match), membership, managers)); err != nil {
		return MatchDetail{}, err
	}
	if input.Score == nil && input.State == nil {
		return MatchDetail{}, fmt.Errorf("%w: score or state is required", service.ErrValidation)
	}
	if match.State != StatePending && match.State != StateDisputed {
		return MatchDetail{}, service.ErrConflict
	}
	var editedScore *Score
	if input.Score != nil {
		score, err := validateScore(match.Sport, match.BestOf, *input.Score)
		if err != nil {
			return MatchDetail{}, err
		}
		editedScore = &score
	}
	var editedState *string
	if input.State != nil {
		switch *input.State {
		case StatePending:
			if match.State != StatePending {
				return MatchDetail{}, service.ErrConflict
			}
		case StateValid, StateVoided:
		default:
			return MatchDetail{}, fmt.Errorf("%w: state must be pending, valid or voided", service.ErrValidation)
		}
		value := *input.State
		editedState = &value
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	auditID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	result, err := s.store.EditMatch(ctx, EditTransition{
		MatchID:                match.ID,
		ActorID:                actorID,
		Score:                  editedScore,
		State:                  editedState,
		Now:                    s.now().UTC(),
		EventID:                eventID,
		AuditID:                auditID,
		Friendly:               match.Friendly,
		NotificationRecipients: participantsExcept(match, actorID),
	})
	if err != nil {
		return MatchDetail{}, err
	}
	if result.Changed {
		s.publishSnapshot(ctx, match.ID, result.State, result.Revision)
	}
	return s.loadDetail(ctx, match.ID, actorID)
}

func normalizeResolution(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "valid", "agree", "agreed", "confirm", "confirmed":
		return DisputeResolutionValid
	case "void", "voided":
		return DisputeResolutionVoided
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

// SubscribeMatch opens a live snapshot subscription for an authenticated
// current group member. Initial carries the current compact snapshot; Updates
// carries later snapshots in publish order.
func (s *Service) SubscribeMatch(ctx context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) (MatchStream, error) {
	if actorID == uuid.Nil || len(sessionID) == 0 {
		return MatchStream{}, service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return MatchStream{}, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return MatchStream{}, err
	}
	if err := service.PolicyError(s.policy.CanViewMatch(actorID, toPolicyMatch(match), membership)); err != nil {
		return MatchStream{}, err
	}
	if !isLiveState(match.State) {
		return MatchStream{}, service.ErrConflict
	}
	updates, unsubscribe, err := s.broker.SubscribeMatch(ctx, StreamMetadata{
		MatchID:   match.ID,
		GroupID:   match.GroupID,
		UserID:    actorID,
		SessionID: append([]byte(nil), sessionID...),
	})
	if err != nil {
		return MatchStream{}, err
	}
	initial, err := s.buildSnapshot(ctx, match.ID)
	if err != nil {
		unsubscribe()
		return MatchStream{}, err
	}
	if !isLiveState(initial.State) {
		unsubscribe()
		return MatchStream{}, service.ErrConflict
	}
	initialUpdate, err := encodeStreamUpdate(initial)
	if err != nil {
		unsubscribe()
		return MatchStream{}, err
	}
	return MatchStream{Initial: initialUpdate, Updates: updates, Unsubscribe: unsubscribe}, nil
}

// RevalidateMatchStream checks that the session and current group membership
// still authorize a live stream, used as the periodic safety net.
func (s *Service) RevalidateMatchStream(ctx context.Context, actorID uuid.UUID, sessionID []byte, matchID uuid.UUID) error {
	if actorID == uuid.Nil || len(sessionID) == 0 {
		return service.ErrUnauthenticated
	}
	if s.sessions == nil {
		return service.ErrUnavailable
	}
	active, err := s.sessions.SessionActive(ctx, sessionID)
	if err != nil {
		return err
	}
	if !active {
		return service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return err
	}
	if err := service.PolicyError(s.policy.CanViewMatch(actorID, toPolicyMatch(match), membership)); err != nil {
		return err
	}
	if !isLiveState(match.State) {
		return service.ErrConflict
	}
	return nil
}

// RemindOpenMatch runs the reminder job without changing match detail.
func (s *Service) RemindOpenMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error {
	return s.store.RemindOpenMatch(ctx, matchID, now)
}

// ExpireMatch moves an open match to expired and publishes its terminal
// snapshot.
func (s *Service) ExpireMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error {
	result, err := s.store.ExpireMatch(ctx, matchID, now)
	if err != nil {
		return err
	}
	if result.Changed {
		s.publishSnapshot(ctx, matchID, result.State, result.Revision)
	}
	return nil
}

// AutoValidateMatch moves an undisputed pending match to valid and publishes
// its terminal snapshot.
func (s *Service) AutoValidateMatch(ctx context.Context, matchID uuid.UUID, now time.Time) error {
	result, err := s.store.AutoValidateMatch(ctx, matchID, now)
	if err != nil {
		return err
	}
	if result.Changed {
		s.publishSnapshot(ctx, matchID, result.State, result.Revision)
	}
	return nil
}

func (s *Service) Shutdown() {
	s.broker.CloseAll()
}

func isLiveState(state string) bool {
	return state == StateOpen || state == StatePending || state == StateDisputed
}

func isTerminalState(state string) bool {
	return state == StateValid || state == StateVoided || state == StateExpired
}

const publishSnapshotTimeout = 5 * time.Second

func encodeStreamUpdate(snapshot Snapshot) (StreamUpdate, error) {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return StreamUpdate{}, err
	}
	return StreamUpdate{State: snapshot.State, Revision: snapshot.Revision, JSON: data}, nil
}

func (s *Service) publishSnapshot(ctx context.Context, matchID uuid.UUID, state string, revision int64) {
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), publishSnapshotTimeout)
	defer cancel()
	snapshot, err := s.buildSnapshot(pubCtx, matchID)
	if err != nil || snapshot.Revision == 0 || (!isLiveState(snapshot.State) && !isTerminalState(snapshot.State)) {
		snapshot = Snapshot{MatchID: matchID, State: state, Revision: revision}
	}
	s.broker.Publish(pubCtx, snapshot)
}

func (s *Service) buildSnapshot(ctx context.Context, matchID uuid.UUID) (Snapshot, error) {
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return Snapshot{}, err
	}
	events, err := s.store.ListEvents(ctx, matchID)
	if err != nil {
		return Snapshot{}, err
	}
	participants := make([]CompactParticipant, 0, len(match.Participants))
	for _, participant := range match.Participants {
		participants = append(participants, CompactParticipant{
			UserID: participant.UserID,
			Name:   participant.Name,
			Side:   participant.Side,
		})
	}
	openSlots := match.OpenSlots
	if openSlots == nil {
		openSlots = make([]string, 0)
	}
	compactEvents := make([]CompactEvent, 0, len(events))
	for _, event := range events {
		compactEvents = append(compactEvents, CompactEvent{
			ID:        event.ID,
			Type:      event.Type,
			ActorID:   event.ActorID,
			CreatedAt: event.CreatedAt,
		})
	}
	return Snapshot{
		MatchID:  match.ID,
		State:    match.State,
		Revision: match.Revision,
		Match: &CompactMatch{
			Score:          match.Score,
			SubmittedBy:    match.SubmittedBy,
			SubmittedAt:    match.SubmittedAt,
			Participants:   participants,
			OpenSlots:      openSlots,
			HasOpenDispute: match.HasOpenDispute,
			Events:         compactEvents,
		},
	}, nil
}

func (s *Service) loadDetail(ctx context.Context, matchID uuid.UUID, actorID uuid.UUID) (MatchDetail, error) {
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return MatchDetail{}, err
	}
	return s.detailFrom(ctx, match, actorID)
}

func (s *Service) loadMatch(ctx context.Context, matchID uuid.UUID) (Match, error) {
	match, err := s.store.GetMatch(ctx, matchID)
	if err != nil {
		return Match{}, err
	}
	return s.attachParticipants(ctx, match)
}

func (s *Service) attachParticipants(ctx context.Context, match Match) (Match, error) {
	participants, err := s.store.ListParticipants(ctx, []uuid.UUID{match.ID})
	if err != nil {
		return Match{}, err
	}
	items := participants[match.ID]
	if items == nil {
		items = make([]Participant, 0)
	}
	match.Participants = items
	match.OpenSlots = computeOpenSlots(match.Format, items)
	return match, nil
}

func (s *Service) detailFrom(ctx context.Context, match Match, actorID uuid.UUID) (MatchDetail, error) {
	events, err := s.store.ListEvents(ctx, match.ID)
	if err != nil {
		return MatchDetail{}, err
	}
	if events == nil {
		events = make([]Event, 0)
	}
	disputes, err := s.store.ListDisputes(ctx, match.ID)
	if err != nil {
		return MatchDetail{}, err
	}
	var openDispute *Dispute
	for index := range disputes {
		if disputes[index].Status == DisputeStatusOpen {
			value := disputes[index]
			openDispute = &value
			break
		}
	}
	match.HasOpenDispute = openDispute != nil
	detail := MatchDetail{
		Match:       match,
		Events:      events,
		OpenDispute: openDispute,
	}
	if actorID != uuid.Nil {
		membership, err := s.membershipFor(ctx, match, actorID)
		if err != nil {
			return MatchDetail{}, err
		}
		managers, err := s.managersFor(ctx, match)
		if err != nil {
			return MatchDetail{}, err
		}
		actor := policy.Actor{UserID: actorID}
		policyMatch := toPolicyMatch(match)
		detail.CanResolve = s.policy.CanResolveMatch(actor, policyMatch, membership, managers).Allowed()
		detail.CanEdit = s.policy.CanEditMatch(actor, policyMatch, membership, managers).Allowed()
	}
	if s.headToHead != nil && actorID != uuid.Nil && policy.IsParticipant(toPolicyMatch(match), actorID) {
		snippet, err := s.headToHead.MatchHeadToHead(ctx, actorID, match.ID)
		if err != nil {
			return MatchDetail{}, err
		}
		detail.HeadToHead = snippet
	}
	return detail, nil
}

func (s *Service) managersFor(ctx context.Context, match Match) ([]policy.Manager, error) {
	if match.GroupID == uuid.Nil {
		return nil, nil
	}
	return s.store.ListGroupManagers(ctx, match.GroupID)
}

func (s *Service) membershipFor(ctx context.Context, match Match, actorID uuid.UUID) (*policy.Membership, error) {
	membership, ok, err := s.store.GetMembership(ctx, match.GroupID, actorID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return &membership, nil
}

func toPolicyMatch(match Match) policy.Match {
	participants := make([]policy.Participant, 0, len(match.Participants))
	for _, participant := range match.Participants {
		participants = append(participants, policy.Participant{
			UserID: participant.UserID,
			Side:   policy.Side(participant.Side),
		})
	}
	return policy.Match{
		ID:           match.ID,
		GroupID:      match.GroupID,
		SubmittedBy:  match.SubmittedBy,
		State:        policy.MatchState(match.State),
		Participants: participants,
		ValidAt:      match.ValidAt,
	}
}

// opposingParticipants returns the participants on the opposite side from
// actorID, excluding the actor and deterministic by user id.
func opposingParticipants(match Match, actorID uuid.UUID) []uuid.UUID {
	actorSide := ""
	for _, participant := range match.Participants {
		if participant.UserID == actorID {
			actorSide = participant.Side
			break
		}
	}
	if actorSide == "" {
		return nil
	}
	recipients := make([]uuid.UUID, 0)
	for _, participant := range match.Participants {
		if participant.UserID != actorID && participant.Side != actorSide {
			recipients = append(recipients, participant.UserID)
		}
	}
	sort.Slice(recipients, func(i, j int) bool {
		return bytesCompareUUID(recipients[i], recipients[j]) < 0
	})
	return recipients
}

// participantsExcept returns every match participant except actorID in a
// deterministic order.
func participantsExcept(match Match, actorID uuid.UUID) []uuid.UUID {
	recipients := make([]uuid.UUID, 0, len(match.Participants))
	for _, participant := range match.Participants {
		if participant.UserID != actorID {
			recipients = append(recipients, participant.UserID)
		}
	}
	sort.Slice(recipients, func(i, j int) bool {
		return bytesCompareUUID(recipients[i], recipients[j]) < 0
	})
	return recipients
}

// disputeNotificationRecipients selects current owners/admins who pass the same
// conflict-of-interest rule as resolution and edits, excluding the opener.
func (s *Service) disputeNotificationRecipients(match Match, managers []policy.Manager, openerID uuid.UUID) []uuid.UUID {
	policyMatch := toPolicyMatch(match)
	recipients := make([]uuid.UUID, 0, len(managers))
	seen := make(map[uuid.UUID]struct{}, len(managers))
	for _, manager := range managers {
		if manager.UserID == uuid.Nil || manager.UserID == openerID {
			continue
		}
		if _, exists := seen[manager.UserID]; exists {
			continue
		}
		membership := &policy.Membership{
			UserID:  manager.UserID,
			GroupID: match.GroupID,
			Role:    manager.Role,
		}
		decision := s.policy.CanResolveMatch(policy.Actor{UserID: manager.UserID}, policyMatch, membership, managers)
		if !decision.Allowed() {
			continue
		}
		seen[manager.UserID] = struct{}{}
		recipients = append(recipients, manager.UserID)
	}
	sort.Slice(recipients, func(i, j int) bool {
		return bytesCompareUUID(recipients[i], recipients[j]) < 0
	})
	return recipients
}

func bytesCompareUUID(a, b uuid.UUID) int {
	for index := range a {
		if a[index] < b[index] {
			return -1
		}
		if a[index] > b[index] {
			return 1
		}
	}
	return 0
}
