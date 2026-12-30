package rails_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/rails"
)

func TestSimulatorRoutes(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://fintech:fintech@localhost:5432/fintech_test?sslmode=disable"
	}
	ctx := context.Background()
	db, err := database.Connect(ctx, dsn)
	if err != nil {
		t.Skipf("test database not available (make test-db): %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := rails.Migrate(ctx, db.DB, dsn); err != nil {
		t.Fatal(err)
	}
	m := rails.New(db)
	mux := http.NewServeMux()
	m.RegisterAdminRoutes(mux)
	do := func(path, body string) int {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return rec.Code
	}

	card, _ := m.Registry().Get("card")
	swift, _ := m.Registry().Get("swift")
	id, wire := uuid.New(), uuid.New()
	for _, x := range []struct {
		r  ports.Rail
		id uuid.UUID
	}{{card, id}, {swift, wire}} {
		if err := x.r.Initiate(ctx, ports.RailInitiateRequest{TransactionID: x.id, Amount: 100, Currency: "PKR", Kind: "topup"}); err != nil {
			t.Fatal(err)
		}
	}

	for _, c := range []struct {
		path, body string
		want       int
	}{
		{"/admin/rails/transactions/" + uuid.NewString() + "/settle", "", http.StatusNotFound},
		{"/admin/rails/transactions/" + id.String() + "/bounce", "{}", http.StatusConflict}, // cards do not bounce
		{"/admin/rails/transactions/" + id.String() + "/settle", "", http.StatusNoContent},
		{"/admin/rails/transactions/" + id.String() + "/settle", "", http.StatusNoContent}, // idempotent
		{"/admin/rails/transactions/" + wire.String() + "/bounce", `{"reason":"account closed"}`, http.StatusNoContent},
		{"/admin/rails/transactions/" + wire.String() + "/settle", "", http.StatusConflict}, // already decided
		{"/admin/rails/card/statements", "", http.StatusCreated},
		{"/admin/rails/pigeon/statements", "", http.StatusNotFound},
		{"/admin/rails/card/statements/lines", `{"ref":"X","kind":"cancel","amount":1,"currency":"PKR"}`, http.StatusBadRequest},
		{"/admin/rails/card/statements/lines", `{"ref":"X","kind":"refund","amount":1,"currency":"PKR"}`, http.StatusBadRequest},
		{"/admin/rails/card/statements/lines", `{"ref":"X","kind":"settle","amount":1,"currency":"PKR"}`, http.StatusNoContent},
	} {
		if got := do(c.path, c.body); got != c.want {
			t.Errorf("POST %s %s: %d, want %d", c.path, c.body, got, c.want)
		}
	}
}
