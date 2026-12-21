package groups

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/adrinand/tabclash-api/internal/service"
)

func TestDefaultSettings(t *testing.T) {
	got := DefaultSettings()
	want := GroupSettings{
		Sports: map[string]SportSettings{
			SportFoosball:    {Enabled: true},
			SportTableTennis: {Enabled: true},
		},
		MatchCreation: MatchCreationMembers,
		InvitePolicy:  InvitePolicyAdmins,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DefaultSettings() = %+v, want %+v", got, want)
	}
}

func TestNormalizeSettingsFillsPartialDocuments(t *testing.T) {
	got := NormalizeSettings(GroupSettings{
		Sports: map[string]SportSettings{
			SportFoosball: {Enabled: true, BestOf: BestOf{Fixed: true, Value: 7}},
		},
	})
	want := GroupSettings{
		Sports: map[string]SportSettings{
			SportFoosball:    {Enabled: true, BestOf: BestOf{Fixed: true, Value: 7}},
			SportTableTennis: {Enabled: false},
		},
		MatchCreation: MatchCreationMembers,
		InvitePolicy:  InvitePolicyAdmins,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("NormalizeSettings() = %+v, want %+v", got, want)
	}
}

func TestNormalizeMatchCreation(t *testing.T) {
	if got := NormalizeSettings(GroupSettings{MatchCreation: "unknown"}); got.MatchCreation != MatchCreationMembers {
		t.Errorf("unknown match_creation normalized to %q, want members", got.MatchCreation)
	}
	if got := NormalizeSettings(GroupSettings{MatchCreation: MatchCreationAdmins}); got.MatchCreation != MatchCreationAdmins {
		t.Errorf("admins normalized to %q, want admins", got.MatchCreation)
	}
}

func TestMergeSettings(t *testing.T) {
	base := DefaultSettings()

	five := BestOf{Fixed: true, Value: 5}
	merged, err := MergeSettings(base, GroupSettingsPatch{
		Sports: map[string]SportSettingsPatch{
			SportFoosball: {BestOf: &five},
		},
	})
	if err != nil {
		t.Fatalf("MergeSettings() error = %v", err)
	}
	if merged.Sports[SportFoosball].BestOf != five {
		t.Errorf("foosball best_of = %+v, want %+v", merged.Sports[SportFoosball].BestOf, five)
	}
	if merged.Sports[SportTableTennis].BestOf != (BestOf{}) {
		t.Errorf("table tennis best_of = %+v, want any", merged.Sports[SportTableTennis].BestOf)
	}

	// Table tennis accepts the widened 1-11 range.
	eleven := BestOf{Fixed: true, Value: 11}
	merged, err = MergeSettings(base, GroupSettingsPatch{
		Sports: map[string]SportSettingsPatch{
			SportTableTennis: {BestOf: &eleven},
		},
	})
	if err != nil || merged.Sports[SportTableTennis].BestOf != eleven {
		t.Errorf("table tennis best_of = %+v, %v; want %+v", merged.Sports[SportTableTennis].BestOf, err, eleven)
	}

	// match_creation accepts the role-based admins policy.
	admins := MatchCreationAdmins
	merged, err = MergeSettings(base, GroupSettingsPatch{MatchCreation: &admins})
	if err != nil || merged.MatchCreation != MatchCreationAdmins {
		t.Errorf("match_creation = %q, %v; want admins", merged.MatchCreation, err)
	}

	// Disabling a sport preserves its format and leaves the other enabled.
	disabled := false
	merged, err = MergeSettings(base, GroupSettingsPatch{
		Sports: map[string]SportSettingsPatch{
			SportFoosball: {Enabled: &disabled},
		},
	})
	if err != nil {
		t.Fatalf("MergeSettings(enabled) error = %v", err)
	}
	if merged.Sports[SportFoosball].Enabled {
		t.Error("foosball was not disabled")
	}
	if !merged.Sports[SportTableTennis].Enabled {
		t.Error("table tennis was disabled")
	}

	// "any" resets a fixed format.
	any := BestOf{}
	merged, err = MergeSettings(merged, GroupSettingsPatch{
		Sports: map[string]SportSettingsPatch{
			SportFoosball: {BestOf: &any},
		},
	})
	if err != nil {
		t.Fatalf("MergeSettings(any) error = %v", err)
	}
	if merged.Sports[SportFoosball].BestOf != (BestOf{}) {
		t.Errorf("foosball best_of = %+v, want any", merged.Sports[SportFoosball].BestOf)
	}

	invalid := []struct {
		name  string
		patch GroupSettingsPatch
	}{
		{
			name:  "unknown sport",
			patch: GroupSettingsPatch{Sports: map[string]SportSettingsPatch{"chess": {}}},
		},
		{
			name: "even best_of",
			patch: GroupSettingsPatch{Sports: map[string]SportSettingsPatch{
				SportFoosball: {BestOf: &BestOf{Fixed: true, Value: 2}},
			}},
		},
		{
			name: "foosball too high",
			patch: GroupSettingsPatch{Sports: map[string]SportSettingsPatch{
				SportFoosball: {BestOf: &BestOf{Fixed: true, Value: 11}},
			}},
		},
		{
			name: "table tennis too low",
			patch: GroupSettingsPatch{Sports: map[string]SportSettingsPatch{
				SportTableTennis: {BestOf: &BestOf{Fixed: true, Value: -1}},
			}},
		},
		{
			name: "all sports disabled",
			patch: GroupSettingsPatch{Sports: map[string]SportSettingsPatch{
				SportFoosball:    {Enabled: &disabled},
				SportTableTennis: {Enabled: &disabled},
			}},
		},
		{
			name:  "unknown match creation",
			patch: GroupSettingsPatch{MatchCreation: strPtr("everyone")},
		},
		{
			name:  "unknown invite policy",
			patch: GroupSettingsPatch{InvitePolicy: strPtr("owner")},
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := MergeSettings(base, tc.patch); !errors.Is(err, service.ErrValidation) {
				t.Errorf("error = %v, want ErrValidation", err)
			}
		})
	}
}

func TestBestOfJSON(t *testing.T) {
	cases := []struct {
		raw  string
		want BestOf
	}{
		{raw: `"any"`, want: BestOf{}},
		{raw: `3`, want: BestOf{Fixed: true, Value: 3}},
	}
	for _, tc := range cases {
		var got BestOf
		if err := json.Unmarshal([]byte(tc.raw), &got); err != nil {
			t.Errorf("Unmarshal(%s) error = %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Unmarshal(%s) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}

	encoded, err := json.Marshal(BestOf{Fixed: true, Value: 5})
	if err != nil || string(encoded) != "5" {
		t.Errorf("Marshal(fixed) = %s, %v; want 5", encoded, err)
	}
	encoded, err = json.Marshal(BestOf{})
	if err != nil || string(encoded) != `"any"` {
		t.Errorf("Marshal(any) = %s, %v; want \"any\"", encoded, err)
	}

	var invalid BestOf
	if err := json.Unmarshal([]byte(`"free"`), &invalid); err == nil {
		t.Error(`Unmarshal("free") succeeded, want error`)
	}
}

func TestNameAndDescriptionValidation(t *testing.T) {
	if name, err := NormalizeName("  Foos  "); err != nil || name != "Foos" {
		t.Errorf("NormalizeName() = %q, %v", name, err)
	}
	if _, err := NormalizeName("   "); !errors.Is(err, service.ErrValidation) {
		t.Errorf("blank name error = %v", err)
	}
	if err := ValidateDescription(string(make([]rune, MaxDescriptionCharacters))); err != nil {
		t.Errorf("max description rejected: %v", err)
	}
}
