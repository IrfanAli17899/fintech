package httpx

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type requestIDKey struct{}

// validRequestID accepts a caller's id only if it is short and plain, so it
// can be logged and echoed safely.
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// RequestID gives every request an id: the caller's X-Request-Id when it is
// usable, a new one otherwise. It is echoed in the response header and
// available to handlers and logs through RequestIDFrom.
func RequestID(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-Id")
		if !validRequestID.MatchString(id) {
			id = uuid.NewString()
		}
		w.Header().Set("X-Request-Id", id)
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

// RequestIDFrom returns the request's id, or "" outside a request.
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// Recover turns a panic in a handler into a 500 with the usual error body,
// logged with its stack, instead of a dropped connection.
func Recover(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p) // the server's own signal to abort; not ours to swallow
				}
				slog.ErrorContext(r.Context(), "panic serving request",
					"method", r.Method, "path", r.URL.Path, "panic", p, "stack", string(debug.Stack()))
				WriteError(w, errdefs.Internalf(nil, "internal error"))
			}
		}()
		h.ServeHTTP(w, r)
	})
}

// AccessLog writes one line per request: method, the route pattern it matched
// (so /transactions/{id} groups, unlike the raw path), status, bytes and
// duration. 5xx are logged as errors. It must wrap the mux directly: the mux
// records the matched pattern on the request it is given.
func AccessLog(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			status := rec.status
			p := recover()
			if p != nil {
				status = http.StatusInternalServerError
			}
			level := slog.LevelInfo
			if status >= 500 {
				level = slog.LevelError
			}
			attrs := []any{"method", r.Method, "route", r.Pattern, "path", r.URL.Path,
				"status", status, "bytes", rec.bytes, "duration_ms", time.Since(start).Milliseconds()}
			if rec.cause != nil {
				attrs = append(attrs, "error", rec.cause.Error())
			}
			slog.Log(r.Context(), level, "request", attrs...)
			if p != nil {
				panic(p) // logged; still Recover's to turn into a response
			}
		}()
		h.ServeHTTP(rec, r)
	})
}

type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
	cause  error
}

func (r *recorder) setCause(err error)          { r.cause = err }
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}
