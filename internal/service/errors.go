// Package service defines shared service-layer errors and contracts.
package service

import "errors"

var (
	// ErrUnauthenticated means no valid authenticated actor is present.
	ErrUnauthenticated = errors.New("unauthenticated")
	// ErrForbidden means an authenticated actor may not perform the action.
	ErrForbidden = errors.New("forbidden")
	// ErrNotFound hides resources the actor cannot access.
	ErrNotFound = errors.New("not found")
	// ErrValidation means a request or domain input is invalid.
	ErrValidation = errors.New("validation failed")
	// ErrConflict means the request conflicts with current state.
	ErrConflict = errors.New("conflict")
	// ErrUnavailable means a dependency or feature is unavailable.
	ErrUnavailable = errors.New("service unavailable")
)
