package e2e

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adrinand/tabclash-api/e2e/client"
)

var (
	e2eBaseURL string
	e2ePool    *pgxpool.Pool
	apiClient  *client.Client
)

func TestMain(m *testing.M) {
	e2eBaseURL = os.Getenv("E2E_BASE_URL")
	dbURL := os.Getenv("E2E_DATABASE_URL")
	if e2eBaseURL == "" || dbURL == "" {
		fmt.Println("e2e: skipping; set E2E_BASE_URL and E2E_DATABASE_URL")
		os.Exit(0)
	}

	connConfig, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		// Do not wrap err: pgx parse errors can contain the connection string.
		fmt.Fprintln(os.Stderr, "e2e: E2E_DATABASE_URL is not a valid Postgres connection string")
		os.Exit(1)
	}
	if !strings.HasSuffix(connConfig.ConnConfig.Database, "_e2e") &&
		!strings.HasSuffix(connConfig.ConnConfig.Database, "_test") {
		fmt.Fprintf(os.Stderr,
			"e2e: refusing destructive tests: E2E_DATABASE_URL connects to database %q, which must end with _e2e or _test\n",
			connConfig.ConnConfig.Database)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, connConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: create database pool: %v\n", err)
		os.Exit(1)
	}
	if err := waitForDatabase(ctx, pool); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: database not ready: %v\n", err)
		pool.Close()
		os.Exit(1)
	}
	e2ePool = pool
	apiClient = client.New(e2eBaseURL)

	if err := waitForAPI(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "e2e: API not ready: %v\n", err)
		pool.Close()
		os.Exit(1)
	}

	code := m.Run()
	pool.Close()
	os.Exit(code)
}

func waitForDatabase(ctx context.Context, pool *pgxpool.Pool) error {
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func waitForAPI(ctx context.Context) error {
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		resp, err := apiClient.Do(requestCtx, http.MethodGet, "/api/health", nil)
		cancel()
		if err == nil && resp.StatusCode == http.StatusOK {
			return nil
		}
		if ctx.Err() != nil {
			if err != nil {
				return err
			}
			return fmt.Errorf("health response: %s", resp)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func resetDatabase(t *testing.T) {
	t.Helper()

	const truncateSQL = `
		TRUNCATE TABLE
			xp_ledger,
			user_achievements,
			match_disputes,
			jobs,
			notifications,
			audit_events,
			rating_changes,
			rating_snapshots,
			group_rating_seeds,
			match_events,
			match_participants,
			matches,
			invites,
			memberships,
			groups,
			merge_tokens,
			sessions,
			identities,
			users,
			slack_connections
		CASCADE
	`
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err = e2ePool.Exec(ctx, truncateSQL)
		cancel()
		if err == nil {
			return
		}
		var pgErr *pgconn.PgError
		retryable := errors.Is(err, context.DeadlineExceeded) ||
			(errors.As(err, &pgErr) && pgErr.Code == "40P01")
		if !retryable {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("reset database: %v", err)
}

type testUser struct {
	ID    string
	Name  string
	Email string
	Token string
}

func seedUser(t *testing.T, name, email string) testUser {
	t.Helper()
	userID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("tabclash-e2e-user:"+email))
	identityID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("tabclash-e2e-identity:"+email))
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		t.Fatalf("generate session token: %v", err)
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	tokenHash := sha256.Sum256([]byte(token))
	now := time.Now().UTC()
	expiresAt := now.Add(24 * time.Hour)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := e2ePool.Exec(ctx, `
		INSERT INTO users (id, name, email, timezone)
		VALUES ($1, $2, $3, 'UTC')
	`, userID, name, email); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := e2ePool.Exec(ctx, `
		INSERT INTO identities (id, user_id, provider, subject)
		VALUES ($1, $2, 'google', $3)
	`, identityID, userID, "e2e-"+email); err != nil {
		t.Fatalf("seed identity: %v", err)
	}
	if _, err := e2ePool.Exec(ctx, `
		INSERT INTO sessions (id, user_id, created_at, last_seen_at, expires_at)
		VALUES ($1, $2, $3, $3, $4)
	`, tokenHash[:], userID, now, expiresAt); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	return testUser{ID: userID.String(), Name: name, Email: email, Token: token}
}

func newSessionClient(user testUser) *client.Client {
	return apiClient.WithSession(user.Token)
}

func backdateMatch(t *testing.T, matchIDs ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, matchID := range matchIDs {
		id, err := uuid.Parse(matchID)
		if err != nil {
			t.Fatalf("parse match id %q: %v", matchID, err)
		}
		tag, err := e2ePool.Exec(ctx, `
			UPDATE matches
			SET created_at = now() - interval '10 minutes'
			WHERE id = $1
		`, id)
		if err != nil {
			t.Fatalf("backdate match %s: %v", matchID, err)
		}
		if tag.RowsAffected() == 0 {
			t.Fatalf("backdate match %s: no match", matchID)
		}
		tag, err = e2ePool.Exec(ctx, `
			UPDATE match_participants
			SET accepted_at = now() - interval '10 minutes'
			WHERE match_id = $1
		`, id)
		if err != nil {
			t.Fatalf("backdate joins for match %s: %v", matchID, err)
		}
		if tag.RowsAffected() == 0 {
			t.Fatalf("backdate joins for match %s: no participants", matchID)
		}
	}
}

func do(t *testing.T, c *client.Client, method, path string, body any, wantStatus int) *client.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := c.Do(ctx, method, path, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s: %s, want status %d", method, path, resp, wantStatus)
	}
	return resp
}

func decodeJSON[T any](t *testing.T, resp *client.Response) T {
	t.Helper()
	var out T
	if err := resp.JSON(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("condition not met within %s", timeout)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

type meResponse struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Email      string `json:"email"`
	Timezone   string `json:"timezone"`
	Identities []struct {
		Provider string `json:"provider"`
	} `json:"identities"`
}

type groupResponse struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Role        string `json:"role"`
	Invite      *struct {
		Active bool   `json:"active"`
		Token  string `json:"token"`
	} `json:"invite"`
}

type groupsResponse struct {
	Groups []groupResponse `json:"groups"`
}

type inviteResponse struct {
	Token string `json:"token"`
}

type groupMembersResponse struct {
	Members []struct {
		UserID string `json:"user_id"`
		Name   string `json:"name"`
		Role   string `json:"role"`
	} `json:"members"`
}

type score struct {
	Final []int   `json:"final"`
	Games [][]int `json:"games,omitempty"`
}

type participant struct {
	UserID     string  `json:"user_id"`
	Name       string  `json:"name"`
	Side       string  `json:"side"`
	AcceptedAt *string `json:"accepted_at"`
}

type matchEvent struct {
	ID        string  `json:"id"`
	Type      string  `json:"type"`
	ActorID   *string `json:"actor_id"`
	CreatedAt string  `json:"created_at"`
}

type matchDetail struct {
	ID           string        `json:"id"`
	GroupID      string        `json:"group_id"`
	CreatedBy    string        `json:"created_by"`
	SubmittedBy  *string       `json:"submitted_by"`
	Sport        string        `json:"sport"`
	Format       string        `json:"format"`
	State        string        `json:"state"`
	BestOf       int           `json:"best_of"`
	Score        *score        `json:"score"`
	Friendly     bool          `json:"friendly"`
	ConfirmedBy  *string       `json:"confirmed_by"`
	ConfirmedAt  *string       `json:"confirmed_at"`
	ValidAt      *string       `json:"valid_at"`
	Revision     int64         `json:"revision"`
	Participants []participant `json:"participants"`
	OpenSlots    []string      `json:"open_slots"`
	Events       []matchEvent  `json:"events"`
	CanResolve   bool          `json:"can_resolve"`
	CanEdit      bool          `json:"can_edit"`
}

type resultResponse struct {
	Match struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"match"`
	Preview any `json:"preview"`
}

type listMatchesResponse struct {
	Matches    []matchDetail `json:"matches"`
	NextCursor *string       `json:"next_cursor"`
}

type notification struct {
	ID      string  `json:"id"`
	Type    string  `json:"type"`
	MatchID *string `json:"match_id"`
	Link    string  `json:"link"`
	ReadAt  *string `json:"read_at"`
}

type notificationsResponse struct {
	Notifications []notification `json:"notifications"`
	UnreadCount   int            `json:"unread_count"`
}

type leaderboardEntry struct {
	Rank          int     `json:"rank"`
	UserID        string  `json:"user_id"`
	Name          string  `json:"name"`
	Rating        int     `json:"rating"`
	MatchesPlayed int     `json:"matches_played"`
	Wins          int     `json:"wins"`
	WinRate       float64 `json:"win_rate"`
	RecentForm    string  `json:"recent_form"`
}

type leaderboardResponse struct {
	GroupID string             `json:"group_id"`
	Sport   string             `json:"sport"`
	Format  string             `json:"format"`
	Entries []leaderboardEntry `json:"entries"`
}

type achievement struct {
	Code     string `json:"code"`
	Name     string `json:"name"`
	Unlocked bool   `json:"unlocked"`
	Progress int    `json:"progress"`
}

type profileResponse struct {
	UserID       string        `json:"user_id"`
	Name         string        `json:"name"`
	IsOwner      bool          `json:"is_owner"`
	Achievements []achievement `json:"achievements"`
}

type achievementsResponse struct {
	Achievements []achievement `json:"achievements"`
}

type xpResponse struct {
	Total int `json:"total"`
}

type snapshot struct {
	MatchID  string        `json:"match_id"`
	State    string        `json:"state"`
	Revision int64         `json:"revision"`
	Match    *compactMatch `json:"match"`
}

type compactMatch struct {
	Score        *score  `json:"score"`
	SubmittedBy  *string `json:"submitted_by"`
	SubmittedAt  *string `json:"submitted_at"`
	Participants []struct {
		UserID string `json:"user_id"`
		Name   string `json:"name"`
		Side   string `json:"side"`
	} `json:"participants"`
	OpenSlots      []string     `json:"open_slots"`
	HasOpenDispute bool         `json:"has_open_dispute"`
	Events         []matchEvent `json:"events"`
}

func createGroup(t *testing.T, owner *client.Client, name string) string {
	t.Helper()
	resp := do(t, owner, http.MethodPost, "/api/groups", map[string]string{
		"name":        name,
		"description": "E2E group",
	}, http.StatusCreated)
	group := decodeJSON[groupResponse](t, resp)
	if group.ID == "" || group.Role != "owner" {
		t.Fatalf("created group = %+v, want id and owner role", group)
	}
	return group.ID
}

func getInviteToken(t *testing.T, owner *client.Client, groupID string) string {
	t.Helper()
	resp := do(t, owner, http.MethodPost, "/api/groups/"+groupID+"/invites", nil, http.StatusOK)
	token := decodeJSON[inviteResponse](t, resp).Token
	if token == "" {
		t.Fatal("invite token is empty")
	}
	return token
}

func joinInvite(t *testing.T, member *client.Client, token string) groupResponse {
	t.Helper()
	resp := do(t, member, http.MethodPost, "/api/invites/"+url.PathEscape(token)+"/join", nil, http.StatusOK)
	return decodeJSON[groupResponse](t, resp)
}

func setupGroup(t *testing.T, owner, member testUser) (string, *client.Client, *client.Client) {
	t.Helper()
	ownerClient := newSessionClient(owner)
	memberClient := newSessionClient(member)
	groupID := createGroup(t, ownerClient, "E2E Group")
	token := getInviteToken(t, ownerClient, groupID)
	joined := joinInvite(t, memberClient, token)
	if joined.ID != groupID || joined.Role != "member" {
		t.Fatalf("joined group = %+v, want group %s as member", joined, groupID)
	}
	return groupID, ownerClient, memberClient
}

func createMatch(t *testing.T, creator *client.Client, groupID string) matchDetail {
	t.Helper()
	resp := do(t, creator, http.MethodPost, "/api/groups/"+groupID+"/matches", map[string]any{
		"sport":  "foosball",
		"format": "singles",
	}, http.StatusCreated)
	detail := decodeJSON[matchDetail](t, resp)
	if detail.State != "open" || detail.Revision != 1 {
		t.Fatalf("created match = %+v, want open revision 1", detail)
	}
	return detail
}

func joinMatch(t *testing.T, player *client.Client, matchID, side string) matchDetail {
	t.Helper()
	resp := do(t, player, http.MethodPost, "/api/matches/"+matchID+"/join", map[string]string{
		"side": side,
	}, http.StatusOK)
	return decodeJSON[matchDetail](t, resp)
}

func getMatch(t *testing.T, c *client.Client, matchID string) matchDetail {
	t.Helper()
	resp := do(t, c, http.MethodGet, "/api/matches/"+matchID, nil, http.StatusOK)
	return decodeJSON[matchDetail](t, resp)
}

func submitResult(t *testing.T, player *client.Client, matchID string, final []int) resultResponse {
	t.Helper()
	resp := do(t, player, http.MethodPost, "/api/matches/"+matchID+"/result", map[string]any{
		"final": final,
	}, http.StatusOK)
	return decodeJSON[resultResponse](t, resp)
}

func confirmResult(t *testing.T, player *client.Client, matchID string) resultResponse {
	t.Helper()
	resp := do(t, player, http.MethodPost, "/api/matches/"+matchID+"/confirm", nil, http.StatusOK)
	return decodeJSON[resultResponse](t, resp)
}

func getNotifications(t *testing.T, user *client.Client) notificationsResponse {
	t.Helper()
	resp := do(t, user, http.MethodGet, "/api/notifications", nil, http.StatusOK)
	return decodeJSON[notificationsResponse](t, resp)
}

func hasEvent(events []matchEvent, eventType string) bool {
	for _, event := range events {
		if event.Type == eventType {
			return true
		}
	}
	return false
}

func hasUnlocked(achievements []achievement, code string) bool {
	for _, item := range achievements {
		if item.Code == code && item.Unlocked {
			return true
		}
	}
	return false
}

func openMatchStream(t *testing.T, c *client.Client, matchID string) *client.SSEStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	stream, err := c.StreamMatch(ctx, matchID)
	if err != nil {
		cancel()
		t.Fatalf("open match stream: %v", err)
	}
	t.Cleanup(func() {
		_ = stream.Close()
		cancel()
	})
	return stream
}

func expectSnapshot(t *testing.T, stream *client.SSEStream, wantState string, wantRevision int64) snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	event, err := stream.Next(ctx)
	cancel()
	if err != nil {
		t.Fatalf("read stream event for state %s revision %d: %v", wantState, wantRevision, err)
	}
	if event.Type != "match_updated" {
		t.Fatalf("stream event type = %q, want match_updated (data: %s)", event.Type, event.Data)
	}
	var snap snapshot
	if err := json.Unmarshal([]byte(event.Data), &snap); err != nil {
		t.Fatalf("decode stream snapshot: %v (data: %s)", err, event.Data)
	}
	if snap.State != wantState || snap.Revision != wantRevision {
		t.Fatalf("snapshot state/revision = %s/%d, want %s/%d (data: %s)",
			snap.State, snap.Revision, wantState, wantRevision, event.Data)
	}
	if snap.Match == nil {
		t.Fatalf("snapshot match is nil for state %s revision %d", wantState, wantRevision)
	}
	return snap
}

func expectStreamClosed(t *testing.T, stream *client.SSEStream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	event, err := stream.Next(ctx)
	cancel()
	if err == nil {
		t.Fatalf("expected stream close, got event %+v", event)
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("stream close error = %v, want io.EOF", err)
	}
}
