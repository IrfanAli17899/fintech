// Package app composes modules into one process. It knows no module by name:
// cmd/ builds the modules and hands them over; app migrates them in order,
// seeds those that seed, serves their routes behind shared middleware with
// health endpoints, runs their background work, and shuts down in reverse.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/httpx"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// Module is one bounded part of the system, as the process sees it. Its name
// is also its Postgres schema.
type Module interface {
	Name() string
	Migrate(ctx context.Context, db *database.DB, dbURL string) error
	RegisterRoutes(mux *http.ServeMux)
	Start(ctx context.Context)
	Stop()
}

// AdminRouter is a module with operator routes. They are served only on the
// admin listener, never on the public one.
type AdminRouter interface {
	RegisterAdminRoutes(mux *http.ServeMux)
}

// MaxBody caps every request body.
const MaxBody = 1 << 20

// Seeder is a module that needs data present before it serves.
type Seeder interface {
	Seed(ctx context.Context) error
}

// Pinger is what readiness needs from the database.
type Pinger interface {
	PingContext(ctx context.Context) error
}

type Server struct {
	DB              Pinger
	Modules         []Module
	RequestTimeout  time.Duration
	ShutdownTimeout time.Duration
}

// Prepare migrates every module in order, then seeds those that seed.
func Prepare(ctx context.Context, db *database.DB, dbURL string, mods []Module) error {
	for _, m := range mods {
		if err := m.Migrate(ctx, db, dbURL); err != nil {
			return fmt.Errorf("migrate %s: %w", m.Name(), err)
		}
	}
	for _, m := range mods {
		if s, ok := m.(Seeder); ok {
			if err := s.Seed(ctx); err != nil {
				return fmt.Errorf("seed %s: %w", m.Name(), err)
			}
		}
	}
	return nil
}

// Handler is every module's routes plus the health endpoints, behind the
// shared middleware: request id, panic recovery, request deadline. Module
// routes get an access-log line each; health probes do not, since an
// orchestrator calls them every few seconds per instance.
func (s *Server) Handler() http.Handler {
	routes := http.NewServeMux()
	for _, m := range s.Modules {
		m.RegisterRoutes(routes)
	}

	mux := http.NewServeMux()
	// liveness: the process is up. Never checks dependencies, so a database
	// outage does not get the process restarted.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	// readiness: it can serve now. A load balancer stops sending traffic
	// while this fails; nothing restarts.
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.DB.PingContext(ctx); err != nil {
			httpx.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "database unreachable"})
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	// a span and latency metric per module request, named by route; the
	// access log sits between, passing the same request so the route the
	// router matched is visible to both
	mux.Handle("/", otelhttp.NewHandler(httpx.AccessLog(routes), "http"))
	return s.wrap(mux)
}

// AdminHandler is every module's admin routes, behind the same middleware,
// for the private admin listener.
func (s *Server) AdminHandler() http.Handler {
	routes := http.NewServeMux()
	for _, m := range s.Modules {
		if a, ok := m.(AdminRouter); ok {
			a.RegisterAdminRoutes(routes)
		}
	}
	return s.wrap(otelhttp.NewHandler(httpx.AccessLog(routes), "admin"))
}

func (s *Server) wrap(h http.Handler) http.Handler {
	return httpx.RequestID(httpx.Recover(httpx.SecurityHeaders(
		httpx.LimitBody(httpx.WithTimeout(h, s.RequestTimeout), MaxBody))))
}

// Run starts every module's background work, serves module routes on ln and
// admin routes on admin until ctx is cancelled, then stops taking connections
// on both, lets in-flight requests finish within ShutdownTimeout, and stops
// the modules in reverse order.
func (s *Server) Run(ctx context.Context, ln, admin net.Listener) error {
	for _, m := range s.Modules {
		m.Start(ctx)
	}
	defer func() {
		for i := len(s.Modules) - 1; i >= 0; i-- {
			s.Modules[i].Stop()
		}
	}()

	servers := []*http.Server{newHTTPServer(s.Handler()), newHTTPServer(s.AdminHandler())}
	listeners := []net.Listener{ln, admin}
	errc := make(chan error, len(servers))
	for i, srv := range servers {
		go func() { errc <- srv.Serve(listeners[i]) }()
	}
	slog.Info("listening", "addr", ln.Addr().String(), "admin_addr", admin.Addr().String())

	var first error
	select {
	case first = <-errc:
	case <-ctx.Done():
	}
	slog.Info("shutting down", "grace", s.ShutdownTimeout.String())
	sctx, cancel := context.WithTimeout(context.Background(), s.ShutdownTimeout)
	defer cancel()
	var errs []error
	if first != nil && !errors.Is(first, http.ErrServerClosed) {
		errs = append(errs, first)
	}
	for _, srv := range servers {
		if err := srv.Shutdown(sctx); err != nil {
			errs = append(errs, fmt.Errorf("shutdown: %w", err))
		}
	}
	remaining := len(servers)
	if first != nil {
		remaining--
	}
	for range remaining {
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func newHTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}
