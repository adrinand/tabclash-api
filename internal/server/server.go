package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/adrinand/tabclash-api/internal/config"
	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service/auth"
	"github.com/adrinand/tabclash-api/internal/service/engagement"
	"github.com/adrinand/tabclash-api/internal/service/groups"
	"github.com/adrinand/tabclash-api/internal/service/matches"
	"github.com/adrinand/tabclash-api/internal/service/ratings"
)

// AuthService is the session/account behavior consumed by HTTP handlers.
type AuthService interface {
	Authenticate(ctx context.Context, rawToken string) (auth.AuthState, error)
	Logout(ctx context.Context, sessionID []byte) error
	LogoutAll(ctx context.Context, userID uuid.UUID) error
	Me(ctx context.Context, userID uuid.UUID) (auth.Me, error)
	UpdateTimezone(ctx context.Context, userID uuid.UUID, timezone string) (auth.Me, error)
	DeleteAccount(ctx context.Context, userID uuid.UUID, sessionCreatedAt time.Time) error
}

// OIDCService is the OIDC sign-in behavior consumed by HTTP handlers.
type OIDCService interface {
	Start(ctx context.Context, provider string) (authURL string, state string, err error)
	Callback(ctx context.Context, provider, code, state string) (auth.OIDCLoginResult, error)
	ConfirmMerge(ctx context.Context, rawToken string) (auth.OIDCLoginResult, error)
	DeclineMerge(ctx context.Context, rawToken string) error
}

// GroupService is the group, membership, and invite behavior consumed by HTTP
// handlers.
type GroupService interface {
	Create(ctx context.Context, actorID uuid.UUID, name, description string) (groups.Group, error)
	List(ctx context.Context, userID uuid.UUID) ([]groups.GroupSummary, error)
	Get(ctx context.Context, userID, groupID uuid.UUID) (groups.GroupDetail, error)
	Update(ctx context.Context, userID, groupID uuid.UUID, input groups.GroupUpdate) (groups.Group, error)
	Delete(ctx context.Context, userID, groupID uuid.UUID) error
	ListMembers(ctx context.Context, userID, groupID uuid.UUID) ([]groups.GroupMember, error)
	ChangeMemberRole(ctx context.Context, userID, groupID, targetID uuid.UUID, role string) (groups.MemberRole, error)
	RemoveMember(ctx context.Context, userID, groupID, targetID uuid.UUID) error
	TransferOwnership(ctx context.Context, userID, groupID, targetID uuid.UUID) error
	CreateInvite(ctx context.Context, userID, groupID uuid.UUID, regenerate bool) (string, error)
	DisableInvite(ctx context.Context, userID, groupID uuid.UUID) error
	Join(ctx context.Context, userID uuid.UUID, token string) (groups.Group, error)
}

// MatchService is the match, share-link, join, and result behavior consumed by
// HTTP handlers.
type MatchService interface {
	CreateGroupMatch(ctx context.Context, actorID, groupID uuid.UUID, input matches.CreateInput) (matches.MatchDetail, error)
	ListGroupMatches(ctx context.Context, actorID, groupID uuid.UUID, params matches.ListParams) (matches.MatchPage, error)
	ListMyMatches(ctx context.Context, actorID uuid.UUID, params matches.ListParams) (matches.MatchPage, error)
	Get(ctx context.Context, actorID, matchID uuid.UUID) (matches.MatchDetail, error)
	Share(ctx context.Context, actorID, matchID uuid.UUID, regenerate bool) (matches.ShareResponse, error)
	Preview(ctx context.Context, token string) (matches.Preview, error)
	Join(ctx context.Context, actorID uuid.UUID, token, side string) (matches.MatchDetail, error)
	SubmitResult(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResultInput) (matches.ResultResponse, error)
	Confirm(ctx context.Context, actorID, matchID uuid.UUID) (matches.ResultResponse, error)
	Dispute(ctx context.Context, actorID, matchID uuid.UUID, input matches.DisputeInput) (matches.DisputeResponse, error)
	Resolve(ctx context.Context, actorID, matchID uuid.UUID, input matches.ResolveInput) (matches.ResultResponse, error)
	Edit(ctx context.Context, actorID, matchID uuid.UUID, input matches.EditInput) (matches.MatchDetail, error)
	SubscribeMatch(ctx context.Context, actorID, matchID uuid.UUID) (<-chan matches.Update, func(), error)
	SubscribeShare(ctx context.Context, token string) (<-chan matches.Update, func(), error)
}

// RatingsService is the group leaderboard behavior consumed by HTTP handlers.
type RatingsService interface {
	Leaderboard(ctx context.Context, actorID, groupID uuid.UUID, sport, format string) (ratings.Leaderboard, error)
}

// EngagementService is the engagement read behavior consumed by HTTP handlers.
type EngagementService interface {
	XP(ctx context.Context, userID uuid.UUID) (engagement.Progress, error)
	Achievements(ctx context.Context, userID uuid.UUID) (engagement.AchievementList, error)
	Streak(ctx context.Context, userID uuid.UUID) (engagement.Streak, error)
	Recap(ctx context.Context, userID uuid.UUID, weekOf string) (engagement.Recap, error)
	Rivalries(ctx context.Context, actorID, groupID uuid.UUID, sport, format string) (engagement.Rivalries, error)
	Profile(ctx context.Context, viewerID, targetID uuid.UUID) (engagement.Profile, error)
	ListNotifications(ctx context.Context, userID uuid.UUID, limit int) ([]engagement.Notification, error)
	MarkNotificationRead(ctx context.Context, userID, notificationID uuid.UUID) error
}

// Server wires the HTTP router, middleware chain, and metrics registry.
type Server struct {
	cfg        config.Config
	logger     *slog.Logger
	auth       AuthService
	oidc       OIDCService
	groups     GroupService
	matches    MatchService
	ratings    RatingsService
	engagement EngagementService

	router *mux.Router

	registry       *prometheus.Registry
	requestCount   *prometheus.CounterVec
	requestLatency *prometheus.HistogramVec

	handler http.Handler
}

// Option configures optional server services.
type Option func(*Server)

// WithRatings attaches the group leaderboard service.
func WithRatings(service RatingsService) Option {
	return func(s *Server) { s.ratings = service }
}

// WithEngagement attaches the engagement/achievements/profile service.
func WithEngagement(service EngagementService) Option {
	return func(s *Server) { s.engagement = service }
}

// New constructs a Server with the health endpoint, account/OIDC routes,
// metrics endpoint, and middleware chain.
func New(cfg config.Config, logger *slog.Logger, auth AuthService, oidc OIDCService, groups GroupService, matches MatchService, opts ...Option) *Server {
	s := &Server{cfg: cfg, logger: logger, auth: auth, oidc: oidc, groups: groups, matches: matches}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	s.registry = prometheus.NewRegistry()
	s.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	s.requestCount = promauto.With(s.registry).NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Total number of HTTP requests.",
	}, []string{"method", "route", "status"})
	s.requestLatency = promauto.With(s.registry).NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "HTTP request duration in seconds.",
		Buckets: prometheus.DefBuckets,
	}, []string{"method", "route", "status"})

	s.router = mux.NewRouter()
	s.router.NotFoundHandler = s.timeoutMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Resource not found")
	}))
	s.router.MethodNotAllowedHandler = s.timeoutMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "Method not allowed")
	}))
	s.router.HandleFunc("/api/health", s.timed(s.handleHealth)).Methods(http.MethodGet)
	s.router.HandleFunc("/api/auth/{provider}/start", s.timed(s.handleOIDCStart)).Methods(http.MethodGet)
	s.router.HandleFunc("/api/auth/{provider}/callback", s.timed(s.handleOIDCCallback)).Methods(http.MethodGet)
	s.router.HandleFunc("/api/auth/merge/confirm", s.timed(s.handleMergeConfirm)).Methods(http.MethodPost)
	s.router.HandleFunc("/api/auth/merge/decline", s.timed(s.handleMergeDecline)).Methods(http.MethodPost)
	s.router.HandleFunc("/api/auth/logout", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleLogout)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/auth/logout-all", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleLogoutAll)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/me", s.timed(s.requireAuthMiddleware(s.handleMe))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/me", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleDeleteMe)))).Methods(http.MethodDelete)
	s.router.HandleFunc("/api/me/timezone", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleUpdateTimezone)))).Methods(http.MethodPut)
	s.router.HandleFunc("/api/me/xp", s.timed(s.requireAuthMiddleware(s.handleGetXP))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/me/achievements", s.timed(s.requireAuthMiddleware(s.handleGetAchievements))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/me/streak", s.timed(s.requireAuthMiddleware(s.handleGetStreak))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/me/recap", s.timed(s.requireAuthMiddleware(s.handleGetRecap))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/users/{id}/profile", s.timed(s.requireAuthMiddleware(s.handleGetProfile))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/notifications", s.timed(s.requireAuthMiddleware(s.handleListNotifications))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/notifications/{id}/read", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleReadNotification)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/groups", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleCreateGroup)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/groups", s.timed(s.requireAuthMiddleware(s.handleListGroups))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/groups/{id}", s.timed(s.requireAuthMiddleware(s.handleGetGroup))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/groups/{id}", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleUpdateGroup)))).Methods(http.MethodPatch)
	s.router.HandleFunc("/api/groups/{id}", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleDeleteGroup)))).Methods(http.MethodDelete)
	s.router.HandleFunc("/api/groups/{id}/invites", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleCreateInvite)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/groups/{id}/invites", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleDeleteInvite)))).Methods(http.MethodDelete)
	s.router.HandleFunc("/api/invites/{token}/join", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleJoinGroup)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/groups/{id}/members", s.timed(s.requireAuthMiddleware(s.handleListMembers))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/groups/{id}/members/{uid}", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleUpdateMember)))).Methods(http.MethodPatch)
	s.router.HandleFunc("/api/groups/{id}/members/{uid}", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleRemoveMember)))).Methods(http.MethodDelete)
	s.router.HandleFunc("/api/groups/{id}/transfer", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleTransferOwnership)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/groups/{id}/matches", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleCreateGroupMatch)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/groups/{id}/matches", s.timed(s.requireAuthMiddleware(s.handleListGroupMatches))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/groups/{id}/leaderboards", s.timed(s.requireAuthMiddleware(s.handleGetLeaderboard))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/groups/{id}/rivalries", s.timed(s.requireAuthMiddleware(s.handleGetRivalries))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/me/matches", s.timed(s.requireAuthMiddleware(s.handleListMyMatches))).Methods(http.MethodGet)
	s.router.HandleFunc("/api/matches/{id}", s.timed(s.requireAuthMiddleware(s.handleGetMatch))).Methods(http.MethodGet)
	s.router.HandleFunc(matchStreamRoute, s.requireAuthMiddleware(s.handleMatchStream)).Methods(http.MethodGet)
	s.router.HandleFunc("/api/matches/{id}/share", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleShareMatch)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/matches/share/{token}", s.timed(s.handlePreviewMatch)).Methods(http.MethodGet)
	s.router.HandleFunc(shareStreamRoute, s.handleShareStream).Methods(http.MethodGet)
	s.router.HandleFunc("/api/matches/share/{token}/join", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleJoinMatch)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/matches/{id}/result", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleSubmitResult)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/matches/{id}/confirm", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleConfirmResult)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/matches/{id}/dispute", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleDisputeResult)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/matches/{id}/resolve", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleResolveMatch)))).Methods(http.MethodPost)
	s.router.HandleFunc("/api/matches/{id}", s.timed(s.requireAuthMiddleware(httpx.RequireJSONRequest(s.handleEditMatch)))).Methods(http.MethodPatch)
	s.router.Handle("/metrics", s.timeoutMiddleware(promhttp.HandlerFor(s.registry, promhttp.HandlerOpts{}))).Methods(http.MethodGet)

	var h http.Handler = s.router
	h = s.recoverMiddleware(h)
	h = s.observeMiddleware(h)
	h = s.requestIDMiddleware(h)
	s.handler = h

	return s
}

// timed applies the per-request timeout middleware to one endpoint.
func (s *Server) timed(handler http.HandlerFunc) http.HandlerFunc {
	return s.timeoutMiddleware(handler).ServeHTTP
}

// Handler returns the fully wrapped HTTP handler.
func (s *Server) Handler() http.Handler {
	return s.handler
}

type healthResponse struct {
	Status string `json:"status"`
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, healthResponse{Status: "ok"})
}

// routeMatch returns the matched route template and a path safe to log.
// Parameterized routes log their template so path variables (such as invite
// tokens) never reach the logs; unmatched requests are logged without a path.
func (s *Server) routeMatch(r *http.Request) (route, logPath string) {
	var match mux.RouteMatch
	if s.router.Match(r, &match) && match.Route != nil {
		if template, err := match.Route.GetPathTemplate(); err == nil && template != "" {
			if len(match.Vars) > 0 {
				return template, template
			}
			return template, r.URL.Path
		}
	}
	return "unmatched", "unmatched"
}
