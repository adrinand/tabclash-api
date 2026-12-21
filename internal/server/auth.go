package server

import (
	"context"

	"github.com/adrinand/tabclash-api/internal/service/auth"
)

type authStateContextKey struct{}

func withAuthState(ctx context.Context, state auth.AuthState) context.Context {
	return context.WithValue(ctx, authStateContextKey{}, state)
}

func authStateFromContext(ctx context.Context) auth.AuthState {
	state, _ := ctx.Value(authStateContextKey{}).(auth.AuthState)
	return state
}
