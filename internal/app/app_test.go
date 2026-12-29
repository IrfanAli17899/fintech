package app_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/irfanali17899/fintech/internal/app"
	"github.com/irfanali17899/fintech/platform/database"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type pinger struct{ err error }

func (p pinger) PingContext(context.Context) error { return p.err }

// fakeModule serves /boom (panics) and /ok, and records its lifecycle.
type fakeModule struct {
	name string
	log  *[]string
}

func (m fakeModule) Name() string                                        { return m.name }
func (m fakeModule) Migrate(context.Context, *database.DB, string) error { return nil }
func (m fakeModule) Start(context.Context)                               { *m.log = append(*m.log, "start "+m.name) }
func (m fakeModule) Stop()                                               { *m.log = append(*m.log, "stop "+m.name) }
func (m fakeModule) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /"+m.name+"/boom", func(http.ResponseWriter, *http.Request) { panic("kaboom") })
	mux.HandleFunc("GET /"+m.name+"/ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
}
func (m fakeModule) RegisterAdminRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /"+m.name+"/admin", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

func get(h http.Handler, path string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	if len(header) == 2 {
		req.Header.Set(header[0], header[1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHealthAndReadiness(t *testing.T) {
	up := (&app.Server{DB: pinger{}, RequestTimeout: time.Second}).Handler()
	if rec := get(up, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("healthz: %d", rec.Code)
	}
	if rec := get(up, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("readyz with database up: %d", rec.Code)
	}

	down := (&app.Server{DB: pinger{err: errors.New("connection refused")}, RequestTimeout: time.Second}).Handler()
	if rec := get(down, "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz with database down: %d, want 503", rec.Code)
	}
	if rec := get(down, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("healthz must not depend on the database: %d", rec.Code)
	}
}

func TestPanicBecomes500AndServingContinues(t *testing.T) {
	var log []string
	h := (&app.Server{DB: pinger{}, Modules: []app.Module{fakeModule{"shop", &log}}, RequestTimeout: time.Second}).Handler()

	rec := get(h, "/shop/boom")
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"message":"internal error"`) {
		t.Fatalf("panic: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "kaboom") {
		t.Fatal("panic value leaked to the client")
	}
	if rec := get(h, "/shop/ok"); rec.Code != http.StatusNoContent {
		t.Fatalf("after a panic: %d", rec.Code)
	}
}

func TestRequestIDIsEchoed(t *testing.T) {
	h := (&app.Server{DB: pinger{}, RequestTimeout: time.Second}).Handler()
	if id := get(h, "/healthz", "X-Request-Id", "req-123").Header().Get("X-Request-Id"); id != "req-123" {
		t.Fatalf("caller's id: %q", id)
	}
	if id := get(h, "/healthz").Header().Get("X-Request-Id"); id == "" {
		t.Fatal("no id generated")
	}
	if id := get(h, "/healthz", "X-Request-Id", "bad id\r\nX-Injected: 1").Header().Get("X-Request-Id"); id == "bad id\r\nX-Injected: 1" || id == "" {
		t.Fatalf("unsafe id must be replaced: %q", id)
	}
}

func TestRunStartsModulesAndStopsThemInReverse(t *testing.T) {
	var log []string
	srv := &app.Server{
		DB:              pinger{},
		Modules:         []app.Module{fakeModule{"a", &log}, fakeModule{"b", &log}},
		RequestTimeout:  time.Second,
		ShutdownTimeout: time.Second,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx, ln, adminLn) }()

	status := func(addr, path string) int {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if s := status(ln.Addr().String(), "/a/ok"); s != http.StatusNoContent {
		t.Fatalf("public route: %d", s)
	}
	if s := status(ln.Addr().String(), "/a/admin"); s != http.StatusNotFound {
		t.Fatalf("admin route on the public listener: %d, want 404", s)
	}
	if s := status(adminLn.Addr().String(), "/a/admin"); s != http.StatusOK {
		t.Fatalf("admin route on the admin listener: %d", s)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(log, ", "); got != "start a, start b, stop b, stop a" {
		t.Fatalf("lifecycle: %s", got)
	}
}

func TestModuleRequestsAreTracedByRouteAndProbesAreNot(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	var log []string
	h := (&app.Server{DB: pinger{}, Modules: []app.Module{fakeModule{"shop", &log}}, RequestTimeout: time.Second}).Handler()
	get(h, "/healthz")
	get(h, "/readyz")
	get(h, "/shop/ok")

	spans := rec.Ended()
	if len(spans) != 1 {
		names := []string{}
		for _, s := range spans {
			names = append(names, s.Name())
		}
		t.Fatalf("want one span (the module request), got %v", names)
	}
	if spans[0].Name() != "GET /shop/ok" {
		t.Fatalf("span name %q, want the route pattern", spans[0].Name())
	}
}
