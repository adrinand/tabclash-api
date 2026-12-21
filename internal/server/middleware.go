package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/adrinand/tabclash-api/internal/httpx"
	"github.com/adrinand/tabclash-api/internal/service"
)

const requestIDHeader = "X-Request-ID"

func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(requestIDHeader)
		parsed, err := uuid.Parse(id)
		if err != nil {
			if generated, genErr := uuid.NewV7(); genErr == nil {
				id = generated.String()
			} else {
				id = uuid.NewString()
			}
		} else {
			id = parsed.String()
		}

		w.Header().Set(requestIDHeader, id)
		ctx := httpx.WithRequestID(r.Context(), id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) requireAuthMiddleware(next http.HandlerFunc) http.HandlerFunc {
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

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.status = code
	r.wroteHeader = true
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(body []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(body)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *statusRecorder) Flush() {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func normalizeMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

func (s *Server) observeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		excluded := r.URL.Path == "/metrics"
		route := "excluded"
		logPath := "excluded"
		if !excluded {
			route, logPath = s.routeMatch(r)
		}

		// Always wrap the writer so downstream recovery and timeout middleware
		// can tell whether a response has already started, even for /metrics.
		recorder := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		if excluded {
			return
		}

		if !recorder.wroteHeader {
			recorder.status = http.StatusOK
		}
		duration := time.Since(start)
		status := strconv.Itoa(recorder.status)
		methodLabel := normalizeMethod(r.Method)

		s.requestCount.WithLabelValues(methodLabel, route, status).Inc()
		s.requestLatency.WithLabelValues(methodLabel, route, status).Observe(duration.Seconds())

		s.logger.InfoContext(r.Context(), "http request",
			"method", r.Method,
			"path", logPath,
			"route", route,
			"status", recorder.status,
			"duration_ms", float64(duration.Microseconds())/1000.0,
			"request_id", httpx.RequestIDFromContext(r.Context()),
		)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				s.logger.ErrorContext(r.Context(), "panic recovered",
					"panic", fmt.Sprint(recovered),
					"stack", string(debug.Stack()),
					"request_id", httpx.RequestIDFromContext(r.Context()),
				)
				if recorder, ok := w.(*statusRecorder); ok && recorder.wroteHeader {
					return
				}
				httpx.WriteError(w, http.StatusInternalServerError, httpx.CodeInternalError, "Internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// timeoutMiddleware bounds each request with a context deadline. Handlers must
// honor the request context for the deadline to be enforced.
func (s *Server) timeoutMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), s.cfg.RequestTimeout)
		defer cancel()

		next.ServeHTTP(w, r.WithContext(ctx))

		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return
		}
		if recorder, ok := w.(*statusRecorder); ok && recorder.wroteHeader {
			return
		}
		httpx.WriteError(w, http.StatusServiceUnavailable, httpx.CodeTimeout, "Request timed out")
	})
}
