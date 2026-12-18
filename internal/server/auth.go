package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
)

type authStateContextKey struct{}

func withAuthState(ctx context.Context, state service.AuthState) context.Context {
	return context.WithValue(ctx, authStateContextKey{}, state)
}

func authStateFromContext(ctx context.Context) service.AuthState {
	state, _ := ctx.Value(authStateContextKey{}).(service.AuthState)
	return state
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawToken := sessionTokenFromRequest(r)
		if rawToken == "" || s.auth == nil {
			httpx.WriteUnauthorized(w)
			return
		}

		state, err := s.auth.Authenticate(r.Context(), rawToken)
		if err != nil {
			if errors.Is(err, service.ErrUnauthenticated) {
				clearSessionCookie(w)
			}
			s.writeServiceError(w, r, err)
			return
		}

		if state.Refreshed {
			setSessionCookie(w, rawToken, state.Session.ExpiresAt)
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r.WithContext(withAuthState(r.Context(), state)))
	}
}
