package placement

// PlacementCount is the raw valid-match and distinct-opponent count for one
// sport and format returned by the ratings store.
type PlacementCount struct {
	Sport     string
	Format    string
	Matches   int
	Opponents int
}

// PlacementProgress is a player's general-board placement progress for one
// sport and format.
type PlacementProgress struct {
	Sport             string `json:"sport"`
	Format            string `json:"format"`
	Matches           int    `json:"matches"`
	Opponents         int    `json:"opponents"`
	MatchesRequired   int    `json:"matches_required"`
	OpponentsRequired int    `json:"opponents_required"`
	Placed            bool   `json:"placed"`
}
