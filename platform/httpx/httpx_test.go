package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/platform/httpx"
)

func TestRateLimitedIs429WithRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, errdefs.RateLimitedf("TOO_MANY_CODES", 1200*time.Millisecond, "wait before asking again"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After %q, want 2 (rounded up)", got)
	}
	if !strings.Contains(rec.Body.String(), `"code":"TOO_MANY_CODES"`) {
		t.Fatalf("body %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	httpx.WriteError(rec, errdefs.RateLimitedf("SLOW_DOWN", 0, "slow down"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "" {
		t.Fatalf("without a known wait: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestOversizedBodyIs413(t *testing.T) {
	h := httpx.LimitBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := httpx.Decode[map[string]string](r)
		httpx.WriteError(w, err)
	}), 16)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{"a":"`+strings.Repeat("x", 64)+`"}`)))
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "BODY_TOO_LARGE") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
