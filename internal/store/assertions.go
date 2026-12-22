package store

import (
	"github.com/adrinand/tabclash-api/internal/service/auth"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/placement"
)

// Compile-time checks that the concrete stores satisfy every consumer-side
// interface they are wired into.
var (
	_ auth.AccountsStore     = (*AccountsStore)(nil)
	_ auth.OIDCStore         = (*AccountsStore)(nil)
	_ groups.Store           = (*GroupsStore)(nil)
	_ matches.Store          = (*MatchesStore)(nil)
	_ placement.RatingsStore = (*RatingsStore)(nil)
)
