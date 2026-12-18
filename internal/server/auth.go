package server

import (
	"context"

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
