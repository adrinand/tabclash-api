package server

import (
	"errors"
	"net/http"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
)

func (s *Server) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, service.ErrUnauthenticated):
		httpx.WriteError(w, http.StatusUnauthorized, httpx.CodeUnauthorized, "No session")
	case errors.Is(err, service.ErrForbidden):
		httpx.WriteError(w, http.StatusForbidden, httpx.CodeForbidden, "Forbidden")
	case errors.Is(err, service.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, httpx.CodeNotFound, "Not found")
	case errors.Is(err, service.ErrValidation):
		httpx.WriteError(w, http.StatusBadRequest, httpx.CodeValidationError, "Invalid request")
	case errors.Is(err, service.ErrMatchTooShort):
		httpx.WriteError(w, http.StatusConflict, httpx.CodeMatchTooShort, "Match duration is too short")
	case errors.Is(err, service.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, httpx.CodeConflict, "Conflict")
	case errors.Is(err, service.ErrUnavailable):
		httpx.WriteError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "Service unavailable")
	default:
		s.logger.ErrorContext(r.Context(), "request failed",
			"request_id", httpx.RequestIDFromContext(r.Context()),
		)
		httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternalError, "Internal server error")
	}
}
