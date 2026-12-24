// Package groups implements group lifecycle, membership, roles, ownership, and
// invite links. Authorization decisions come from the shared policy service.
package groups

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/policy"
)

// inviteTokenBytes is the entropy of an invite token before base64 encoding.
const inviteTokenBytes = 32

// Store persists groups, memberships, and invites.
type Store interface {
	CreateGroup(ctx context.Context, groupID, createdBy uuid.UUID, name, description string, settings GroupSettings, inviteToken string) error
	ListGroupsForUser(ctx context.Context, userID uuid.UUID) ([]GroupSummary, error)
	GetGroup(ctx context.Context, groupID uuid.UUID) (Group, error)
	UpdateGroup(ctx context.Context, groupID uuid.UUID, name, description string, settings GroupSettings) error
	SoftDeleteGroup(ctx context.Context, groupID uuid.UUID, deletedAt time.Time) error
	ListMembers(ctx context.Context, groupID uuid.UUID) ([]GroupMember, error)
	GetMembership(ctx context.Context, groupID, userID uuid.UUID) (policy.Membership, bool, error)
	UpdateMemberRole(ctx context.Context, groupID, userID uuid.UUID, role policy.Role) error
	DeleteMembership(ctx context.Context, groupID, userID uuid.UUID) error
	TransferOwnership(ctx context.Context, groupID, fromUserID, toUserID uuid.UUID) error
	EnsureInvite(ctx context.Context, groupID, createdBy uuid.UUID, token string, regenerate bool) (string, error)
	GetInvite(ctx context.Context, groupID uuid.UUID) (string, bool, error)
	DisableInvites(ctx context.Context, groupID uuid.UUID) error
	JoinByInvite(ctx context.Context, token string, userID uuid.UUID) (Group, error)
}

// PolicyService is the authorization behavior consumed by group services.
type PolicyService interface {
	CanCreateGroup(actor policy.Actor) policy.Decision
	CanViewGroup(actorID, groupID uuid.UUID, membership *policy.Membership) policy.Decision
	CanManageGroup(actorID, groupID uuid.UUID, membership *policy.Membership) policy.Decision
	CanDeleteGroup(actorID, groupID uuid.UUID, membership *policy.Membership) policy.Decision
	CanChangeMemberRole(actorID, groupID uuid.UUID, membership, target *policy.Membership, newRole policy.Role) policy.Decision
	CanViewInvite(actorID, groupID uuid.UUID, membership *policy.Membership, invitePolicy policy.InvitePolicy) policy.Decision
	CanLeaveGroup(actorID, groupID uuid.UUID, membership *policy.Membership) policy.Decision
	CanManageMember(actorID, groupID uuid.UUID, membership, target *policy.Membership) policy.Decision
	CanTransferOwnership(actorID, groupID uuid.UUID, membership, target *policy.Membership) policy.Decision
}

// StreamRevoker publishes targeted revocation control messages for live match
// streams after membership changes.
type StreamRevoker interface {
	RevokeMembership(ctx context.Context, groupID, userID uuid.UUID)
	RevokeGroup(ctx context.Context, groupID uuid.UUID)
}

// Service implements group, membership, and invite behavior.
type Service struct {
	store   Store
	policy  PolicyService
	revoker StreamRevoker
	now     func() time.Time
}

// NewService constructs a Service with its dependencies and live-stream
// revocation publisher.
func NewService(store Store, policyService PolicyService, revoker StreamRevoker) *Service {
	return &Service{store: store, policy: policyService, revoker: revoker, now: time.Now}
}

// Create creates a group, its owner membership, and its invite token
// atomically.
func (s *Service) Create(ctx context.Context, actorID uuid.UUID, name, description string) (Group, error) {
	if err := service.PolicyError(s.policy.CanCreateGroup(policy.Actor{UserID: actorID})); err != nil {
		return Group{}, err
	}
	trimmedName, err := NormalizeName(name)
	if err != nil {
		return Group{}, err
	}
	if err := ValidateDescription(description); err != nil {
		return Group{}, err
	}
	groupID, err := uuid.NewV7()
	if err != nil {
		return Group{}, err
	}
	inviteToken, err := newInviteToken()
	if err != nil {
		return Group{}, err
	}
	settings := DefaultSettings()
	if err := s.store.CreateGroup(ctx, groupID, actorID, trimmedName, description, settings, inviteToken); err != nil {
		return Group{}, err
	}
	return Group{
		ID:          groupID,
		Name:        trimmedName,
		Description: description,
		Settings:    settings,
		Role:        GroupRoleOwner,
	}, nil
}

// List returns the groups the user belongs to, ordered by join time.
func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]GroupSummary, error) {
	if userID == uuid.Nil {
		return nil, service.ErrUnauthenticated
	}
	return s.store.ListGroupsForUser(ctx, userID)
}

// Get returns a group and the caller's role. Non-members get ErrNotFound.
// Admins and owners always get the invite link state; other members get it
// only when the group's invite policy is members.
func (s *Service) Get(ctx context.Context, userID, groupID uuid.UUID) (GroupDetail, error) {
	membership, ok, err := s.store.GetMembership(ctx, groupID, userID)
	if err != nil {
		return GroupDetail{}, err
	}
	if !ok {
		return GroupDetail{}, service.ErrNotFound
	}
	if err := service.PolicyError(s.policy.CanViewGroup(userID, groupID, &membership)); err != nil {
		return GroupDetail{}, err
	}
	group, err := s.store.GetGroup(ctx, groupID)
	if err != nil {
		return GroupDetail{}, err
	}
	group.Settings = NormalizeSettings(group.Settings)
	group.Role = string(membership.Role)

	detail := GroupDetail{Group: group}
	invitePolicy := policy.InvitePolicy(group.Settings.InvitePolicy)
	if s.policy.CanViewInvite(userID, groupID, &membership, invitePolicy).Allowed() {
		token, found, err := s.store.GetInvite(ctx, groupID)
		if err != nil {
			return GroupDetail{}, err
		}
		if found {
			detail.Invite = &GroupInvite{Active: true, Token: token}
		}
	}
	return detail, nil
}

// Update applies a partial update to a group. Only admins and owners may call
// it; a member without that role gets ErrForbidden and a non-member ErrNotFound.
func (s *Service) Update(ctx context.Context, userID, groupID uuid.UUID, input GroupUpdate) (Group, error) {
	membership, ok, err := s.store.GetMembership(ctx, groupID, userID)
	if err != nil {
		return Group{}, err
	}
	if !ok {
		return Group{}, service.ErrNotFound
	}
	if err := service.PolicyError(s.policy.CanManageGroup(userID, groupID, &membership)); err != nil {
		return Group{}, err
	}
	if input.Name == nil && input.Description == nil && input.Settings == nil {
		return Group{}, fmt.Errorf("%w: no fields to update", service.ErrValidation)
	}

	current, err := s.store.GetGroup(ctx, groupID)
	if err != nil {
		return Group{}, err
	}

	name := current.Name
	if input.Name != nil {
		name, err = NormalizeName(*input.Name)
		if err != nil {
			return Group{}, err
		}
	}
	description := current.Description
	if input.Description != nil {
		if err := ValidateDescription(*input.Description); err != nil {
			return Group{}, err
		}
		description = *input.Description
	}
	settings := NormalizeSettings(current.Settings)
	if input.Settings != nil {
		settings, err = MergeSettings(settings, *input.Settings)
		if err != nil {
			return Group{}, err
		}
	}

	if err := s.store.UpdateGroup(ctx, groupID, name, description, settings); err != nil {
		return Group{}, err
	}
	return Group{
		ID:          groupID,
		Name:        name,
		Description: description,
		Settings:    settings,
		Role:        string(membership.Role),
	}, nil
}

// Delete soft-deletes a group and removes its invite link. Only the owner
// may call it.
func (s *Service) Delete(ctx context.Context, userID, groupID uuid.UUID) error {
	membership, ok, err := s.store.GetMembership(ctx, groupID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return service.ErrNotFound
	}
	if err := service.PolicyError(s.policy.CanDeleteGroup(userID, groupID, &membership)); err != nil {
		return err
	}
	if err := s.store.SoftDeleteGroup(ctx, groupID, s.now().UTC()); err != nil {
		return err
	}
	if s.revoker != nil {
		s.revoker.RevokeGroup(ctx, groupID)
	}
	return nil
}

// ListMembers returns a group's members. Only members may call it.
func (s *Service) ListMembers(ctx context.Context, userID, groupID uuid.UUID) ([]GroupMember, error) {
	membership, ok, err := s.store.GetMembership(ctx, groupID, userID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, service.ErrNotFound
	}
	if err := service.PolicyError(s.policy.CanViewGroup(userID, groupID, &membership)); err != nil {
		return nil, err
	}
	return s.store.ListMembers(ctx, groupID)
}

// ChangeMemberRole promotes or demotes a non-owner member.
func (s *Service) ChangeMemberRole(ctx context.Context, userID, groupID, targetID uuid.UUID, role string) (MemberRole, error) {
	if role != GroupRoleAdmin && role != GroupRoleMember {
		return MemberRole{}, fmt.Errorf("%w: role must be admin or member", service.ErrValidation)
	}
	actor, target, err := s.memberships(ctx, userID, groupID, targetID)
	if err != nil {
		return MemberRole{}, err
	}
	if err := service.PolicyError(s.policy.CanChangeMemberRole(userID, groupID, actor, target, policy.Role(role))); err != nil {
		return MemberRole{}, err
	}
	if err := s.store.UpdateMemberRole(ctx, groupID, targetID, policy.Role(role)); err != nil {
		return MemberRole{}, err
	}
	return MemberRole{UserID: targetID, Role: role}, nil
}

// RemoveMember removes a non-owner member. A non-owner may target themselves
// to leave; the owner cannot be removed.
func (s *Service) RemoveMember(ctx context.Context, userID, groupID, targetID uuid.UUID) error {
	actor, target, err := s.memberships(ctx, userID, groupID, targetID)
	if err != nil {
		return err
	}
	var decision policy.Decision
	if targetID == userID {
		decision = s.policy.CanLeaveGroup(userID, groupID, actor)
	} else {
		decision = s.policy.CanManageMember(userID, groupID, actor, target)
	}
	if err := service.PolicyError(decision); err != nil {
		return err
	}
	if err := s.store.DeleteMembership(ctx, groupID, targetID); err != nil {
		return err
	}
	if s.revoker != nil {
		s.revoker.RevokeMembership(ctx, groupID, targetID)
	}
	return nil
}

// TransferOwnership transfers ownership to an existing admin of the group.
func (s *Service) TransferOwnership(ctx context.Context, userID, groupID, targetID uuid.UUID) error {
	actor, target, err := s.memberships(ctx, userID, groupID, targetID)
	if err != nil {
		return err
	}
	if err := service.PolicyError(s.policy.CanTransferOwnership(userID, groupID, actor, target)); err != nil {
		return err
	}
	return s.store.TransferOwnership(ctx, groupID, userID, targetID)
}

// CreateInvite returns the group's invite token. A disabled link is reissued
// with a fresh token; regenerate replaces the current token in place.
func (s *Service) CreateInvite(ctx context.Context, userID, groupID uuid.UUID, regenerate bool) (string, error) {
	membership, ok, err := s.store.GetMembership(ctx, groupID, userID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", service.ErrNotFound
	}
	if err := service.PolicyError(s.policy.CanManageGroup(userID, groupID, &membership)); err != nil {
		return "", err
	}
	token, err := newInviteToken()
	if err != nil {
		return "", err
	}
	return s.store.EnsureInvite(ctx, groupID, userID, token, regenerate)
}

// DisableInvite removes the group's invite token.
func (s *Service) DisableInvite(ctx context.Context, userID, groupID uuid.UUID) error {
	membership, ok, err := s.store.GetMembership(ctx, groupID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return service.ErrNotFound
	}
	if err := service.PolicyError(s.policy.CanManageGroup(userID, groupID, &membership)); err != nil {
		return err
	}
	return s.store.DisableInvites(ctx, groupID)
}

// Join redeems an invite token. Joining is idempotent: an existing member gets
// the group back with their current role.
func (s *Service) Join(ctx context.Context, userID uuid.UUID, token string) (Group, error) {
	if userID == uuid.Nil {
		return Group{}, service.ErrUnauthenticated
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return Group{}, service.ErrNotFound
	}
	group, err := s.store.JoinByInvite(ctx, token, userID)
	if err != nil {
		return Group{}, err
	}
	group.Settings = NormalizeSettings(group.Settings)
	return group, nil
}

func (s *Service) memberships(ctx context.Context, userID, groupID, targetID uuid.UUID) (*policy.Membership, *policy.Membership, error) {
	actor, ok, err := s.store.GetMembership(ctx, groupID, userID)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, service.ErrNotFound
	}
	target, targetOK, err := s.store.GetMembership(ctx, groupID, targetID)
	if err != nil {
		return nil, nil, err
	}
	var targetPtr *policy.Membership
	if targetOK {
		targetPtr = &target
	}
	return &actor, targetPtr, nil
}

func newInviteToken() (string, error) {
	buf := make([]byte, inviteTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
