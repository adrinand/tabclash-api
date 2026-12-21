package groups

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Group sport, policy, and role values. They mirror the text enums enforced by
// the database CHECK constraints and the policy package.
const (
	SportFoosball    = "foosball"
	SportTableTennis = "table_tennis"

	MatchCreationMembers          = "members"
	MatchCreationParticipantsOnly = "participants_only"

	InvitePolicyAdmins  = "admins"
	InvitePolicyMembers = "members"

	GroupRoleOwner  = "owner"
	GroupRoleAdmin  = "admin"
	GroupRoleMember = "member"

	bestOfAny = "any"
)

// GroupSettings is a group's settings document, stored as one validated jsonb
// object in groups.settings. Every known sport is always present.
type GroupSettings struct {
	Sports        map[string]SportSettings `json:"sports"`
	MatchCreation string                   `json:"match_creation"`
	InvitePolicy  string                   `json:"invite_policy"`
}

// SportSettings is a group's configuration for one sport.
type SportSettings struct {
	Enabled bool   `json:"enabled"`
	BestOf  BestOf `json:"best_of"`
}

// GroupSettingsPatch is a partial settings update. Nil fields are unchanged.
type GroupSettingsPatch struct {
	Sports        map[string]SportSettingsPatch
	MatchCreation *string
	InvitePolicy  *string
}

// SportSettingsPatch is a partial update for one sport. Nil fields are
// unchanged.
type SportSettingsPatch struct {
	Enabled *bool
	BestOf  *BestOf
}

// GroupUpdate is a partial group update. Nil fields are unchanged.
type GroupUpdate struct {
	Name        *string
	Description *string
	Settings    *GroupSettingsPatch
}

// GroupSummary is a group as listed for one member.
type GroupSummary struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Role        string    `json:"role"`
}

// Group is a group with settings and the caller's role.
type Group struct {
	ID          uuid.UUID     `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Settings    GroupSettings `json:"settings"`
	Role        string        `json:"role"`
}

// GroupInvite is a group's redeemable invite link. It is populated for admins
// and owners, and for members when the group's invite policy allows it.
type GroupInvite struct {
	Active bool   `json:"active"`
	Token  string `json:"token"`
}

// GroupDetail is a group with the caller's role and, when the caller may see
// it, the invite link state. Invite is null when the group has no link or the
// caller cannot view it under the invite policy.
type GroupDetail struct {
	Group
	Invite *GroupInvite `json:"invite"`
}

// GroupMember is one member of a group.
type GroupMember struct {
	UserID   uuid.UUID `json:"user_id"`
	Name     string    `json:"name"`
	Avatar   *string   `json:"avatar"`
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
}

// MemberRole is the result of promoting or demoting a member.
type MemberRole struct {
	UserID uuid.UUID `json:"user_id"`
	Role   string    `json:"role"`
}

// BestOf is a group's scoring format for one sport: a fixed, odd number of
// games, or "any" so the match creator chooses. The zero value means "any".
type BestOf struct {
	Fixed bool
	Value int
}

// MarshalJSON encodes "any" or the fixed number.
func (b BestOf) MarshalJSON() ([]byte, error) {
	if !b.Fixed {
		return json.Marshal(bestOfAny)
	}
	return json.Marshal(b.Value)
}

// UnmarshalJSON accepts "any" or an integer. Oddness and range are validated
// when settings are merged.
func (b *BestOf) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		if text != bestOfAny {
			return fmt.Errorf("best_of must be %q or an odd number", bestOfAny)
		}
		*b = BestOf{}
		return nil
	}
	var number int
	if err := json.Unmarshal(data, &number); err != nil {
		return fmt.Errorf("best_of must be %q or an odd number", bestOfAny)
	}
	*b = BestOf{Fixed: true, Value: number}
	return nil
}
