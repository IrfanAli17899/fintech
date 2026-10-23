package httpx

import (
	"context"
	"log"
	"net/http"
	"regexp"
	"runtime/debug"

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
				log.Printf("panic serving %s %s (request %s): %v\n%s", r.Method, r.URL.Path, RequestIDFrom(r.Context()), p, debug.Stack())
				WriteError(w, errdefs.Internalf(nil, "internal error"))
			}
		}()
		h.ServeHTTP(w, r)
	})
}
