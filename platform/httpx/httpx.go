package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

var statusByCategory = map[errdefs.Category]int{
	errdefs.Validation:      http.StatusBadRequest,
	errdefs.Unauthenticated: http.StatusUnauthorized,
	errdefs.Forbidden:       http.StatusForbidden,
	errdefs.NotFound:        http.StatusNotFound,
	errdefs.Conflict:        http.StatusConflict,
	errdefs.RateLimited:     http.StatusTooManyRequests,
	errdefs.TooLarge:        http.StatusRequestEntityTooLarge,
	errdefs.Internal:        http.StatusInternalServerError,
}

type errorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// --- input ---

// Decode reads exactly one JSON value into a T. A field T does not have is
// refused, not ignored: on a money API a misspelt field must not silently
// fall back to its zero value.
func Decode[T any](r *http.Request) (T, error) {
	var v T
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(&v)
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		return v, errdefs.TooLargef("BODY_TOO_LARGE", "request body is over %d bytes", tooBig.Limit)
	case err != nil && strings.HasPrefix(err.Error(), "json: unknown field "):
		return v, errdefs.Validationf("UNKNOWN_FIELD", "request body has %s", strings.TrimPrefix(err.Error(), "json: "))
	case err != nil:
		return v, errdefs.Validationf("INVALID_JSON", "request body is not valid JSON")
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return v, errdefs.Validationf("INVALID_JSON", "request body must be a single JSON value")
	}
	return v, nil
}

func PathUUID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, errdefs.Validationf("INVALID_ID", "%s must be a uuid", name)
	}
	return id, nil
}

func Query(r *http.Request, names ...string) map[string]string {
	q := r.URL.Query()
	out := make(map[string]string, len(names))
	for _, n := range names {
		out[n] = q.Get(n)
	}
	return out
}

// --- output ---

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// WriteError writes err as the error body. The cause of an internal error
// goes to the request's access-log line, which carries its trace and request
// ids; without AccessLog in front it is logged here, without them.
func WriteError(w http.ResponseWriter, err error) {
	var e *errdefs.Error
	if !errors.As(err, &e) {
		e = errdefs.Internalf(err, "internal error")
	}
	if e.Category == errdefs.Internal {
		cause := e.Cause
		if cause == nil {
			cause = errors.New(e.Message)
		}
		if rec, ok := w.(interface{ setCause(error) }); ok {
			rec.setCause(cause)
		} else {
			slog.Error("internal error", "error", cause)
		}
	}
	status, ok := statusByCategory[e.Category]
	if !ok {
		status = http.StatusInternalServerError
	}
	if e.RetryAfter > 0 {
		// whole seconds, rounded up: 1.2s must not tell the caller 1s
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(e.RetryAfter.Seconds()))))
	}
	WriteJSON(w, status, errorResponse{Code: e.Code, Message: e.Message})
}

func Respond(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, status, v)
}

func OK(w http.ResponseWriter, v any, err error)      { Respond(w, http.StatusOK, v, err) }
func Created(w http.ResponseWriter, v any, err error) { Respond(w, http.StatusCreated, v, err) }

func NoContent(w http.ResponseWriter, err error) {
	if err != nil {
		WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// LimitBody caps every request body at n bytes; Decode turns a longer one
// into 413 BODY_TOO_LARGE.
func LimitBody(h http.Handler, n int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, n)
		h.ServeHTTP(w, r)
	})
}

// SecurityHeaders marks every response as JSON that must not be sniffed,
// framed or cached.
func SecurityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}

// WithTimeout bounds every request's context, so a stuck dependency (a lock
// wait, a pool wait, a rail call) gives the connection back instead of holding
// it until the client goes away.
func WithTimeout(h http.Handler, d time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), d)
		defer cancel()
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}
