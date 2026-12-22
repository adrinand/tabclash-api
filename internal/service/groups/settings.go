package groups

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/adrinand/tabclash-api/internal/service"
)

const (
	MaxNameCharacters        = 100
	MaxDescriptionCharacters = 1000
)

var (
	sportOrder          = []string{SportFoosball, SportTableTennis}
	bestOfAllowedRanges = map[string]struct{ min, max int }{
		SportFoosball:    {min: 1, max: 9},
		SportTableTennis: {min: 1, max: 11},
	}
)

// DefaultSettings returns the settings a newly created group starts with.
func DefaultSettings() GroupSettings {
	return NormalizeSettings(GroupSettings{})
}

// NormalizeSettings fills defaults and canonicalizes a settings document. It
// is safe on partial or legacy documents because every read passes through it.
func NormalizeSettings(settings GroupSettings) GroupSettings {
	sports := make(map[string]SportSettings, len(sportOrder))
	if len(settings.Sports) == 0 {
		for _, sport := range sportOrder {
			sports[sport] = SportSettings{Enabled: true}
		}
	} else {
		anyEnabled := false
		for _, sport := range sportOrder {
			current, ok := settings.Sports[sport]
			if !ok {
				current = SportSettings{}
			}
			sports[sport] = current
			if current.Enabled {
				anyEnabled = true
			}
		}
		if !anyEnabled {
			for _, sport := range sportOrder {
				current := sports[sport]
				current.Enabled = true
				sports[sport] = current
			}
		}
	}

	matchCreation := settings.MatchCreation
	if matchCreation != MatchCreationMembers && matchCreation != MatchCreationAdmins {
		matchCreation = MatchCreationMembers
	}
	invitePolicy := settings.InvitePolicy
	if invitePolicy != InvitePolicyAdmins && invitePolicy != InvitePolicyMembers {
		invitePolicy = InvitePolicyAdmins
	}

	return GroupSettings{
		Sports:        sports,
		MatchCreation: matchCreation,
		InvitePolicy:  invitePolicy,
	}
}

// MergeSettings applies a partial settings update over base and validates the
// result. Unknown sports, non-odd or out-of-range best-of values, disabling
// every sport, and unknown policy values are rejected.
func MergeSettings(base GroupSettings, patch GroupSettingsPatch) (GroupSettings, error) {
	merged := NormalizeSettings(base)

	for sport, sportPatch := range patch.Sports {
		current, ok := merged.Sports[sport]
		if !ok {
			return GroupSettings{}, fmt.Errorf("%w: unknown sport %q", service.ErrValidation, sport)
		}
		if sportPatch.Enabled != nil {
			current.Enabled = *sportPatch.Enabled
		}
		if sportPatch.BestOf != nil {
			if err := validateBestOf(sport, *sportPatch.BestOf); err != nil {
				return GroupSettings{}, err
			}
			current.BestOf = *sportPatch.BestOf
		}
		merged.Sports[sport] = current
	}

	anyEnabled := false
	for _, sport := range sportOrder {
		if merged.Sports[sport].Enabled {
			anyEnabled = true
			break
		}
	}
	if !anyEnabled {
		return GroupSettings{}, fmt.Errorf("%w: at least one sport must stay enabled", service.ErrValidation)
	}

	if patch.MatchCreation != nil {
		switch *patch.MatchCreation {
		case MatchCreationMembers, MatchCreationAdmins:
			merged.MatchCreation = *patch.MatchCreation
		default:
			return GroupSettings{}, fmt.Errorf("%w: unknown match creation policy %q", service.ErrValidation, *patch.MatchCreation)
		}
	}

	if patch.InvitePolicy != nil {
		switch *patch.InvitePolicy {
		case InvitePolicyAdmins, InvitePolicyMembers:
			merged.InvitePolicy = *patch.InvitePolicy
		default:
			return GroupSettings{}, fmt.Errorf("%w: unknown invite policy %q", service.ErrValidation, *patch.InvitePolicy)
		}
	}

	return NormalizeSettings(merged), nil
}

// ValidateBestOfValue validates a concrete best_of odd number within the
// sport's allowed range.
func ValidateBestOfValue(sport string, value int) error {
	allowed, ok := bestOfAllowedRanges[sport]
	if !ok {
		return fmt.Errorf("%w: unknown sport %q", service.ErrValidation, sport)
	}
	if value < allowed.min || value > allowed.max || value%2 == 0 {
		return fmt.Errorf("%w: best_of for %s must be an odd number between %d and %d", service.ErrValidation, sport, allowed.min, allowed.max)
	}
	return nil
}

func validateBestOf(sport string, value BestOf) error {
	if !value.Fixed {
		if _, ok := bestOfAllowedRanges[sport]; !ok {
			return fmt.Errorf("%w: unknown sport %q", service.ErrValidation, sport)
		}
		return nil
	}
	return ValidateBestOfValue(sport, value.Value)
}

// Rules exposes group settings normalization and best-of validation to other
// services without coupling them to the group service's persistence.
type Rules struct{}

// NewRules constructs the stateless settings rules helper.
func NewRules() Rules { return Rules{} }

// NormalizeSettings fills defaults and canonicalizes a settings document.
func (Rules) NormalizeSettings(settings GroupSettings) GroupSettings {
	return NormalizeSettings(settings)
}

// ValidateBestOf validates a concrete best_of odd number within the sport's
// allowed range.
func (Rules) ValidateBestOf(sport string, value int) error {
	return ValidateBestOfValue(sport, value)
}

// NormalizeName trims a group name and validates its length.
func NormalizeName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", fmt.Errorf("%w: name is required", service.ErrValidation)
	}
	if utf8.RuneCountInString(trimmed) > MaxNameCharacters {
		return "", fmt.Errorf("%w: name must be at most %d characters", service.ErrValidation, MaxNameCharacters)
	}
	return trimmed, nil
}

// ValidateDescription validates a group description length.
func ValidateDescription(description string) error {
	if utf8.RuneCountInString(description) > MaxDescriptionCharacters {
		return fmt.Errorf("%w: description must be at most %d characters", service.ErrValidation, MaxDescriptionCharacters)
	}
	return nil
}
