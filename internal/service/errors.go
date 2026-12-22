// Package service defines shared service-layer errors and the mapping from
// policy decisions to those errors.
package service

import (
	"errors"

	"github.com/adrinand/tabclash-api/internal/service/policy"
)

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
	// ErrMatchTooShort means a result was submitted before the minimum match
	// duration since the latest lobby join elapsed.
	ErrMatchTooShort = errors.New("match too short")
)

// PolicyError maps a policy denial to the shared service error that transport
// handlers translate into HTTP status codes.
func PolicyError(decision policy.Decision) error {
	if decision.Allowed() {
		return nil
	}
	switch decision.Reason() {
	case policy.DenyUnauthenticated:
		return ErrUnauthenticated
	case policy.DenyNotFound:
		return ErrNotFound
	default:
		return ErrForbidden
	}
}
