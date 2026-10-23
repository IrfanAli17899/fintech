package obs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/irfanali17899/fintech/platform/httpx"
	"github.com/irfanali17899/fintech/platform/obs"
)

// capture installs a JSON logger writing into a buffer as the default for one
// test, and returns the records it wrote.
func capture(t *testing.T, level slog.Level) func() []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(obs.NewLogger(&buf, level, true))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func() []map[string]any {
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if line == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("not JSON: %s", line)
			}
			out = append(out, m)
		}
		return out
	}
}

func TestRequestIDIsOnEveryLineOfARequest(t *testing.T) {
	records := capture(t, slog.LevelInfo)
	h := httpx.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "inside the handler")
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-Id", "req-42")
	h.ServeHTTP(httptest.NewRecorder(), req)
	slog.InfoContext(context.Background(), "outside any request")

	got := records()
	if got[0]["request_id"] != "req-42" {
		t.Fatalf("line inside the request: %v", got[0])
	}
	if _, has := got[1]["request_id"]; has {
		t.Fatalf("line outside a request must not carry an id: %v", got[1])
	}
}

func TestAccessLogLine(t *testing.T) {
	records := capture(t, slog.LevelInfo)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /transactions/{id}", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /fail", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	// the order the server uses: request id outside, access log around the mux
	h := httpx.RequestID(httpx.Recover(httpx.AccessLog(mux)))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/transactions/abc", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/fail", nil))

	got := records()
	ok, fail := got[0], got[1]
	if ok["route"] != "GET /transactions/{id}" || ok["status"] != float64(200) || ok["bytes"] != float64(2) || ok["level"] != "INFO" {
		t.Fatalf("2xx line: %v", ok)
	}
	if ok["request_id"] == nil || ok["request_id"] == "" {
		t.Fatalf("access line has no request id: %v", ok)
	}
	if fail["status"] != float64(502) || fail["level"] != "ERROR" {
		t.Fatalf("5xx line: %v", fail)
	}
}

func TestLevelFilters(t *testing.T) {
	records := capture(t, slog.LevelWarn)
	slog.Info("quiet")
	slog.Warn("loud")
	if got := records(); len(got) != 1 || got[0]["msg"] != "loud" {
		t.Fatalf("%v", got)
	}
}
