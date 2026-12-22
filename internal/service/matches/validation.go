package matches

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/service"
	"github.com/adrinand/tabclash-api/internal/service/groups"
)

const shareTokenBytes = 32

type cursorPayload struct {
	CreatedAt time.Time `json:"created_at"`
	ID        uuid.UUID `json:"id"`
}

func newShareToken() (string, error) {
	buf := make([]byte, shareTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func encodeCursor(match Match) string {
	raw, _ := json.Marshal(cursorPayload{CreatedAt: match.CreatedAt, ID: match.ID})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(raw string) (time.Time, uuid.UUID, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return time.Time{}, uuid.Nil, fmt.Errorf("%w: invalid cursor", service.ErrValidation)
	}
	var payload cursorPayload
	if err := json.Unmarshal(decoded, &payload); err != nil || payload.ID == uuid.Nil || payload.CreatedAt.IsZero() {
		return time.Time{}, uuid.Nil, fmt.Errorf("%w: invalid cursor", service.ErrValidation)
	}
	return payload.CreatedAt, payload.ID, nil
}

func normalizeListLimit(limit int) (int, error) {
	if limit == 0 {
		return DefaultListLimit, nil
	}
	if limit < 1 || limit > MaxListLimit {
		return 0, fmt.Errorf("%w: limit must be between 1 and %d", service.ErrValidation, MaxListLimit)
	}
	return limit, nil
}

func validateListFilters(params ListParams) error {
	if params.Sport != "" && params.Sport != SportFoosball && params.Sport != SportTableTennis {
		return fmt.Errorf("%w: unknown sport %q", service.ErrValidation, params.Sport)
	}
	if params.Format != "" && params.Format != FormatSingles && params.Format != FormatDoubles {
		return fmt.Errorf("%w: unknown format %q", service.ErrValidation, params.Format)
	}
	switch params.State {
	case "", StateOpen, StateExpired, StatePending, StateValid, StateDisputed, StateVoided:
	default:
		return fmt.Errorf("%w: unknown state %q", service.ErrValidation, params.State)
	}
	return nil
}

// resolveBestOf validates sport, format, and the concrete best_of snapshot.
// group is nil for a general match; otherwise the sport must be enabled and a
// fixed group format must be used.
func (s *Service) resolveBestOf(sport, format string, requested *int, group *groups.GroupSettings) (int, error) {
	if sport != SportFoosball && sport != SportTableTennis {
		return 0, fmt.Errorf("%w: unknown sport %q", service.ErrValidation, sport)
	}
	if format != FormatSingles && format != FormatDoubles {
		return 0, fmt.Errorf("%w: unknown format %q", service.ErrValidation, format)
	}

	if group == nil {
		if requested == nil {
			return 1, nil
		}
		if err := s.groupRules.ValidateBestOf(sport, *requested); err != nil {
			return 0, err
		}
		return *requested, nil
	}

	settings, ok := group.Sports[sport]
	if !ok {
		return 0, fmt.Errorf("%w: unknown sport %q", service.ErrValidation, sport)
	}
	if !settings.Enabled {
		return 0, fmt.Errorf("%w: sport %q is disabled for this group", service.ErrValidation, sport)
	}
	if settings.BestOf.Fixed {
		if requested != nil && *requested != settings.BestOf.Value {
			return 0, fmt.Errorf("%w: best_of must be %d for this group and sport", service.ErrValidation, settings.BestOf.Value)
		}
		return settings.BestOf.Value, nil
	}
	if requested == nil {
		return 1, nil
	}
	if err := s.groupRules.ValidateBestOf(sport, *requested); err != nil {
		return 0, err
	}
	return *requested, nil
}

func sportGameTarget(sport string) (int, error) {
	switch sport {
	case SportFoosball:
		return 10, nil
	case SportTableTennis:
		return 11, nil
	default:
		return 0, fmt.Errorf("%w: unknown sport %q", service.ErrValidation, sport)
	}
}

// validateScore validates a submitted result against the match's sport and
// best_of and returns the canonical score to store.
func validateScore(sport string, bestOf int, input ResultInput) (Score, error) {
	target, err := sportGameTarget(sport)
	if err != nil {
		return Score{}, err
	}
	if len(input.Final) != 2 {
		return Score{}, fmt.Errorf("%w: final must contain two scores", service.ErrValidation)
	}
	if input.Final[0] < 0 || input.Final[1] < 0 {
		return Score{}, fmt.Errorf("%w: scores must be non-negative", service.ErrValidation)
	}

	if bestOf == 1 {
		if input.GamesPresent {
			return Score{}, fmt.Errorf("%w: games must be omitted when best_of is 1", service.ErrValidation)
		}
		if _, err := validateGame(input.Final, target); err != nil {
			return Score{}, err
		}
		return Score{Final: append([]int(nil), input.Final...)}, nil
	}

	if !input.GamesPresent {
		return Score{}, fmt.Errorf("%w: games is required when best_of is greater than 1", service.ErrValidation)
	}
	if len(input.Games) == 0 {
		return Score{}, fmt.Errorf("%w: games must contain at least one game", service.ErrValidation)
	}

	requiredWins := bestOf/2 + 1
	var wins [2]int
	for index, game := range input.Games {
		winner, err := validateGame(game, target)
		if err != nil {
			return Score{}, err
		}
		wins[winner]++
		if wins[winner] > requiredWins {
			return Score{}, fmt.Errorf("%w: series cannot exceed %d wins", service.ErrValidation, requiredWins)
		}
		if index < len(input.Games)-1 && (wins[0] >= requiredWins || wins[1] >= requiredWins) {
			return Score{}, fmt.Errorf("%w: no games may follow the deciding game", service.ErrValidation)
		}
	}
	if wins[0] > requiredWins || wins[1] > requiredWins {
		return Score{}, fmt.Errorf("%w: series cannot exceed %d wins", service.ErrValidation, requiredWins)
	}
	if wins[0] == wins[1] || (wins[0] != requiredWins && wins[1] != requiredWins) {
		return Score{}, fmt.Errorf("%w: series must end when one side reaches %d wins", service.ErrValidation, requiredWins)
	}
	if input.Final[0] != wins[0] || input.Final[1] != wins[1] {
		return Score{}, fmt.Errorf("%w: final must match the games won per side", service.ErrValidation)
	}
	games := make([][]int, len(input.Games))
	for index, game := range input.Games {
		games[index] = append([]int(nil), game...)
	}
	return Score{Final: append([]int(nil), input.Final...), Games: games}, nil
}

// validateGame checks one game's points and returns the winning side index.
func validateGame(points []int, target int) (int, error) {
	if len(points) != 2 {
		return 0, fmt.Errorf("%w: each game must contain two scores", service.ErrValidation)
	}
	if points[0] < 0 || points[1] < 0 {
		return 0, fmt.Errorf("%w: scores must be non-negative", service.ErrValidation)
	}
	if points[0] == points[1] {
		return 0, fmt.Errorf("%w: a game cannot be tied", service.ErrValidation)
	}
	winner := 0
	if points[1] > points[0] {
		winner = 1
	}
	high, low := points[winner], points[1-winner]
	if high < target {
		return 0, fmt.Errorf("%w: a game winner must reach %d points", service.ErrValidation, target)
	}
	if high-low < 2 {
		return 0, fmt.Errorf("%w: a game winner must lead by at least 2 points", service.ErrValidation)
	}
	return winner, nil
}

func scoresEqual(a, b *Score) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if !intSlicesEqual(a.Final, b.Final) || len(a.Games) != len(b.Games) {
		return false
	}
	for index := range a.Games {
		if !intSlicesEqual(a.Games[index], b.Games[index]) {
			return false
		}
	}
	return true
}

func intSlicesEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func slotCapacity(format string) int {
	if format == FormatDoubles {
		return 2
	}
	return 1
}

func computeOpenSlots(format string, participants []Participant) []string {
	capacity := slotCapacity(format)
	var counts [2]int
	for _, participant := range participants {
		switch participant.Side {
		case SideA:
			counts[0]++
		case SideB:
			counts[1]++
		}
	}
	slots := make([]string, 0, 2*capacity)
	for index, side := range []string{SideA, SideB} {
		for used := counts[index]; used < capacity; used++ {
			slots = append(slots, side)
		}
	}
	return slots
}
