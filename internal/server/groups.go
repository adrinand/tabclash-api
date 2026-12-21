package server

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/gorilla/mux"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service/groups"
)

type createGroupRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type updateGroupRequest struct {
	Name        *string             `json:"name"`
	Description *string             `json:"description"`
	Settings    *groupSettingsPatch `json:"settings"`
}

type groupSettingsPatch struct {
	Sports        map[string]sportSettingsPatch `json:"sports"`
	MatchCreation *string                       `json:"match_creation"`
	InvitePolicy  *string                       `json:"invite_policy"`
}

type sportSettingsPatch struct {
	Enabled *bool          `json:"enabled"`
	BestOf  *groups.BestOf `json:"best_of"`
}

type updateMemberRequest struct {
	Role string `json:"role"`
}

type transferOwnershipRequest struct {
	UserID string `json:"user_id"`
}

type createInviteRequest struct {
	Regenerate bool `json:"regenerate"`
}

type groupListResponse struct {
	Groups []groups.GroupSummary `json:"groups"`
}

type groupMembersResponse struct {
	Members []groups.GroupMember `json:"members"`
}

type inviteResponse struct {
	Token string `json:"token"`
}

func (s *Server) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	var request createGroupRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	state := authStateFromContext(r.Context())
	group, err := s.groups.Create(r.Context(), state.User.ID, request.Name, request.Description)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, group)
}

func (s *Server) handleListGroups(w http.ResponseWriter, r *http.Request) {
	state := authStateFromContext(r.Context())
	groupList, err := s.groups.List(r.Context(), state.User.ID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, groupListResponse{Groups: groupList})
}

func (s *Server) handleGetGroup(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	group, err := s.groups.Get(r.Context(), state.User.ID, groupID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, group)
}

func (s *Server) handleUpdateGroup(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	var request updateGroupRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	update := groups.GroupUpdate{Name: request.Name, Description: request.Description}
	if request.Settings != nil {
		patch := &groups.GroupSettingsPatch{
			MatchCreation: request.Settings.MatchCreation,
			InvitePolicy:  request.Settings.InvitePolicy,
		}
		if request.Settings.Sports != nil {
			patch.Sports = make(map[string]groups.SportSettingsPatch, len(request.Settings.Sports))
			for sport, sportPatch := range request.Settings.Sports {
				patch.Sports[sport] = groups.SportSettingsPatch{
					Enabled: sportPatch.Enabled,
					BestOf:  sportPatch.BestOf,
				}
			}
		}
		update.Settings = patch
	}

	state := authStateFromContext(r.Context())
	group, err := s.groups.Update(r.Context(), state.User.ID, groupID, update)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, group)
}

func (s *Server) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	if err := s.groups.Delete(r.Context(), state.User.ID, groupID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListMembers(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	members, err := s.groups.ListMembers(r.Context(), state.User.ID, groupID)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, groupMembersResponse{Members: members})
}

func (s *Server) handleUpdateMember(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	targetID, ok := memberIDFromRequest(w, r)
	if !ok {
		return
	}
	var request updateMemberRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	state := authStateFromContext(r.Context())
	result, err := s.groups.ChangeMemberRole(r.Context(), state.User.ID, groupID, targetID, request.Role)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	targetID, ok := memberIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	if err := s.groups.RemoveMember(r.Context(), state.User.ID, groupID, targetID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTransferOwnership(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	var request transferOwnershipRequest
	if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
		httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
		return
	}
	targetID, err := uuid.Parse(request.UserID)
	if err != nil || targetID == uuid.Nil {
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "user_id is required")
		return
	}
	state := authStateFromContext(r.Context())
	if err := s.groups.TransferOwnership(r.Context(), state.User.ID, groupID, targetID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	var request createInviteRequest
	if r.ContentLength != 0 {
		if apiErr := httpx.DecodeJSON(w, r, &request); apiErr != nil {
			httpx.WriteError(w, apiErr.Status, apiErr.Code, apiErr.Message)
			return
		}
	}
	state := authStateFromContext(r.Context())
	token, err := s.groups.CreateInvite(r.Context(), state.User.ID, groupID, request.Regenerate)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, inviteResponse{Token: token})
}

func (s *Server) handleDeleteInvite(w http.ResponseWriter, r *http.Request) {
	groupID, ok := groupIDFromRequest(w, r)
	if !ok {
		return
	}
	state := authStateFromContext(r.Context())
	if err := s.groups.DisableInvite(r.Context(), state.User.ID, groupID); err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleJoinGroup(w http.ResponseWriter, r *http.Request) {
	token := mux.Vars(r)["token"]
	state := authStateFromContext(r.Context())
	group, err := s.groups.Join(r.Context(), state.User.ID, token)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, group)
}

func groupIDFromRequest(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	groupID, err := uuid.Parse(mux.Vars(r)["id"])
	if err != nil || groupID == uuid.Nil {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Not found")
		return uuid.Nil, false
	}
	return groupID, true
}

func memberIDFromRequest(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	targetID, err := uuid.Parse(mux.Vars(r)["uid"])
	if err != nil || targetID == uuid.Nil {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Not found")
		return uuid.Nil, false
	}
	return targetID, true
}
