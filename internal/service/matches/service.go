package matches

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

const defaultPublicAppURL = "https://tabclash.party"

// Service implements match lobby, share link, join, and result behavior.
type Service struct {
	store        Store
	policy       *policy.PolicyService
	broker       *matchUpdateBroker
	publicAppURL string
	now          func() time.Time
}

// NewService constructs a Service with the share-link base URL.
func NewService(store Store, policyService *policy.PolicyService, publicAppURL string) *Service {
	baseURL := strings.TrimRight(strings.TrimSpace(publicAppURL), "/")
	if baseURL == "" {
		baseURL = defaultPublicAppURL
	}
	return &Service{
		store:        store,
		policy:       policyService,
		broker:       newMatchUpdateBroker(),
		publicAppURL: baseURL,
		now:          time.Now,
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
	settings := groups.NormalizeSettings(group.Settings)
	if err := policyError(s.policy.CanCreateMatch(actorID, groupID, &membership, policy.MatchCreationPolicy(settings.MatchCreation))); err != nil {
		return MatchDetail{}, err
	}
	bestOf, err := resolveBestOf(input.Sport, input.Format, input.BestOf, &settings)
	if err != nil {
		return MatchDetail{}, err
	}
	return s.createMatch(ctx, actorID, &groupID, input.Sport, input.Format, bestOf)
}

// CreateGeneralMatch creates an open lobby with no owning group.
func (s *Service) CreateGeneralMatch(ctx context.Context, actorID uuid.UUID, input CreateInput) (MatchDetail, error) {
	if err := policyError(s.policy.CanCreateGeneralMatch(policy.Actor{UserID: actorID})); err != nil {
		return MatchDetail{}, err
	}
	bestOf, err := resolveBestOf(input.Sport, input.Format, input.BestOf, nil)
	if err != nil {
		return MatchDetail{}, err
	}
	return s.createMatch(ctx, actorID, nil, input.Sport, input.Format, bestOf)
}

func (s *Service) createMatch(ctx context.Context, actorID uuid.UUID, groupID *uuid.UUID, sport, format string, bestOf int) (MatchDetail, error) {
	matchID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	token, err := newShareToken()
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
		CreatedAt:  now,
		ShareToken: token,
	}
	participant := Participant{UserID: actorID, Side: SideA, AcceptedAt: &now}
	event := Event{ID: eventID, Type: "created", ActorID: &creator, Data: json.RawMessage(`{}`), CreatedAt: now}
	if err := s.store.CreateMatch(ctx, match, participant, event); err != nil {
		return MatchDetail{}, err
	}
	return s.loadDetail(ctx, matchID)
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
	if err := policyError(s.policy.CanViewGroup(actorID, groupID, &membership)); err != nil {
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

// ListMyMatches lists every match the caller participated in, group and
// general, with cursor pagination.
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

// Get returns a match detail with share link and event timeline.
func (s *Service) Get(ctx context.Context, actorID, matchID uuid.UUID) (MatchDetail, error) {
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return MatchDetail{}, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return MatchDetail{}, err
	}
	if err := policyError(s.policy.CanViewMatch(actorID, toPolicyMatch(match), membership)); err != nil {
		return MatchDetail{}, err
	}
	return s.detailFrom(ctx, match)
}

// Share returns the current share link or rotates the token when regenerate is
// true.
func (s *Service) Share(ctx context.Context, actorID, matchID uuid.UUID, regenerate bool) (ShareResponse, error) {
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return ShareResponse{}, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return ShareResponse{}, err
	}
	if err := policyError(s.policy.CanShareMatch(actorID, toPolicyMatch(match), membership)); err != nil {
		return ShareResponse{}, err
	}
	if regenerate {
		token, err := newShareToken()
		if err != nil {
			return ShareResponse{}, err
		}
		oldToken, err := s.store.RotateShareToken(ctx, match.ID, token)
		if err != nil {
			return ShareResponse{}, err
		}
		match.ShareToken = token
		s.broker.publish(match.ID, match.State, "")
		s.broker.invalidateToken(oldToken)
	}
	return ShareResponse{
		Token:     match.ShareToken,
		URL:       s.shareURL(match.ShareToken),
		OpenSlots: match.OpenSlots,
	}, nil
}

// Preview returns the public view of a match by share token.
func (s *Service) Preview(ctx context.Context, token string) (Preview, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Preview{}, service.ErrNotFound
	}
	match, err := s.store.GetMatchByShareToken(ctx, token)
	if err != nil {
		return Preview{}, err
	}
	match, err = s.attachParticipants(ctx, match)
	if err != nil {
		return Preview{}, err
	}
	var group *GroupPreview
	if match.GroupID != nil {
		groupContext, err := s.store.GetGroupContext(ctx, *match.GroupID)
		if err != nil {
			return Preview{}, err
		}
		group = &GroupPreview{ID: groupContext.ID, Name: groupContext.Name}
	}
	participants := make([]PreviewParticipant, 0, len(match.Participants))
	for _, participant := range match.Participants {
		participants = append(participants, PreviewParticipant{
			UserID: participant.UserID,
			Name:   participant.Name,
			Avatar: participant.Avatar,
			Side:   participant.Side,
		})
	}
	return Preview{
		Sport:        match.Sport,
		Format:       match.Format,
		BestOf:       match.BestOf,
		State:        match.State,
		Group:        group,
		Participants: participants,
		OpenSlots:    match.OpenSlots,
	}, nil
}

// Join claims an open slot through a share token. Joining is acceptance and is
// idempotent for an existing participant.
func (s *Service) Join(ctx context.Context, actorID uuid.UUID, token, side string) (MatchDetail, error) {
	if actorID == uuid.Nil {
		return MatchDetail{}, service.ErrUnauthenticated
	}
	if side != SideA && side != SideB {
		return MatchDetail{}, service.ErrValidation
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return MatchDetail{}, service.ErrNotFound
	}
	match, err := s.store.GetMatchByShareToken(ctx, token)
	if err != nil {
		return MatchDetail{}, err
	}
	match, err = s.attachParticipants(ctx, match)
	if err != nil {
		return MatchDetail{}, err
	}
	if policy.IsParticipant(toPolicyMatch(match), actorID) {
		return s.detailFrom(ctx, match)
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return MatchDetail{}, err
	}
	if err := policyError(s.policy.CanJoinSharedMatch(policy.Actor{UserID: actorID}, toPolicyMatch(match), membership)); err != nil {
		return MatchDetail{}, err
	}
	if match.State != StateOpen {
		return MatchDetail{}, service.ErrConflict
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return MatchDetail{}, err
	}
	acceptedAt := s.now().UTC()
	if err := s.store.JoinMatch(ctx, JoinInput{
		MatchID:    match.ID,
		UserID:     actorID,
		Side:       side,
		AcceptedAt: acceptedAt,
		EventID:    eventID,
	}); err != nil {
		return MatchDetail{}, err
	}
	detail, err := s.loadDetail(ctx, match.ID)
	if err != nil {
		s.broker.publish(match.ID, match.State, "")
		return MatchDetail{}, err
	}
	s.broker.publish(match.ID, detail.State, "")
	return detail, nil
}

// SubmitResult validates and records a result, moving the match from open to
// pending. The provisional preview is null until the rating engine is wired.
func (s *Service) SubmitResult(ctx context.Context, actorID, matchID uuid.UUID, input ResultInput) (ResultResponse, error) {
	if actorID == uuid.Nil {
		return ResultResponse{}, service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return ResultResponse{}, err
	}
	decision := s.policy.CanSubmitResult(actorID, toPolicyMatch(match))
	if !decision.Allowed() {
		if decision.Reason() == policy.DenyUnauthenticated {
			return ResultResponse{}, service.ErrUnauthenticated
		}
		return ResultResponse{}, service.ErrConflict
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

	eventID, err := uuid.NewV7()
	if err != nil {
		return ResultResponse{}, err
	}
	submittedAt := s.now().UTC()
	err = s.store.MarkResultPending(ctx, ResultTransition{
		MatchID:     match.ID,
		UserID:      actorID,
		Score:       score,
		SubmittedAt: submittedAt,
		EventID:     eventID,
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
	s.broker.publish(match.ID, StatePending, UpdateStatusScoreSubmitted)
	s.broker.closeMatch(match.ID)
	return pendingResponse, nil
}

// SubscribeMatch opens a live update subscription for an authenticated viewer
// with the same access rules as Get.
func (s *Service) SubscribeMatch(ctx context.Context, actorID, matchID uuid.UUID) (<-chan Update, func(), error) {
	if actorID == uuid.Nil {
		return nil, nil, service.ErrUnauthenticated
	}
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return nil, nil, err
	}
	membership, err := s.membershipFor(ctx, match, actorID)
	if err != nil {
		return nil, nil, err
	}
	if err := policyError(s.policy.CanViewMatch(actorID, toPolicyMatch(match), membership)); err != nil {
		return nil, nil, err
	}
	return s.subscribeOpenMatch(ctx, match, "", actorID)
}

// SubscribeShare opens a live update subscription for a public share token.
// Rotating the token closes the subscription and rejects future connects.
func (s *Service) SubscribeShare(ctx context.Context, token string) (<-chan Update, func(), error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, nil, service.ErrNotFound
	}
	match, err := s.store.GetMatchByShareToken(ctx, token)
	if err != nil {
		return nil, nil, err
	}
	if match.GroupID != nil {
		if _, err := s.store.GetGroupContext(ctx, *match.GroupID); err != nil {
			return nil, nil, err
		}
	}
	return s.subscribeOpenMatch(ctx, match, token, uuid.Nil)
}

// subscribeOpenMatch registers and revalidates a stream for an open match. The
// post-subscribe recheck is required because the terminal score_submitted
// event (or a share-token rotation) can commit between the initial read and
// broker registration; the event would be published before this subscriber
// existed and could not close it.
func (s *Service) subscribeOpenMatch(ctx context.Context, match Match, shareToken string, userID uuid.UUID) (<-chan Update, func(), error) {
	if match.State != StateOpen {
		return nil, nil, service.ErrConflict
	}
	updates, unsubscribe, err := func() (<-chan Update, func(), error) {
		if shareToken == "" {
			return s.broker.subscribeMatch(match.ID, userID)
		}
		return s.broker.subscribeToken(match.ID, shareToken)
	}()
	if err != nil {
		return nil, nil, err
	}
	recheck := func() (Match, error) {
		if shareToken == "" {
			return s.store.GetMatch(ctx, match.ID)
		}
		return s.store.GetMatchByShareToken(ctx, shareToken)
	}
	current, err := recheck()
	if err != nil {
		unsubscribe()
		return nil, nil, err
	}
	if shareToken != "" && current.ID != match.ID {
		unsubscribe()
		return nil, nil, service.ErrNotFound
	}
	if current.State != StateOpen {
		unsubscribe()
		return nil, nil, service.ErrConflict
	}
	return updates, unsubscribe, nil
}

// Shutdown closes every open live stream so server shutdown does not wait on
// long-lived requests.
func (s *Service) Shutdown() {
	s.broker.closeAll()
}

func (s *Service) loadDetail(ctx context.Context, matchID uuid.UUID) (MatchDetail, error) {
	match, err := s.loadMatch(ctx, matchID)
	if err != nil {
		return MatchDetail{}, err
	}
	return s.detailFrom(ctx, match)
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

func (s *Service) detailFrom(ctx context.Context, match Match) (MatchDetail, error) {
	events, err := s.store.ListEvents(ctx, match.ID)
	if err != nil {
		return MatchDetail{}, err
	}
	if events == nil {
		events = make([]Event, 0)
	}
	return MatchDetail{
		Match:  match,
		Share:  Share{Token: match.ShareToken, URL: s.shareURL(match.ShareToken)},
		Events: events,
	}, nil
}

func (s *Service) membershipFor(ctx context.Context, match Match, actorID uuid.UUID) (*policy.Membership, error) {
	if match.GroupID == nil {
		return nil, nil
	}
	membership, ok, err := s.store.GetMembership(ctx, *match.GroupID, actorID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return &membership, nil
}

func (s *Service) shareURL(token string) string {
	return s.publicAppURL + "/m/" + token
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

func policyError(decision policy.Decision) error {
	if decision.Allowed() {
		return nil
	}
	switch decision.Reason() {
	case policy.DenyUnauthenticated:
		return service.ErrUnauthenticated
	case policy.DenyNotFound:
		return service.ErrNotFound
	default:
		return service.ErrForbidden
	}
}
