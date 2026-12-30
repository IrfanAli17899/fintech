package adapters_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/rails"
	"github.com/irfanali17899/fintech/rails/internal/adapters"
	"github.com/irfanali17899/fintech/rails/internal/domain"
	"github.com/irfanali17899/fintech/rails/internal/persistence"
)

type env struct {
	db        *database.DB
	attempts  *persistence.AttemptRepo
	decisions *persistence.DecisionRepo
	store     adapters.Store
	card      *adapters.CardRail
	swift     *adapters.SwiftRail
	raast     *adapters.RTPRail
	sim       *adapters.Simulator
	registry  *adapters.Registry
}

var migrateOnce sync.Once

// connectTestDB connects and brings the rails schema up to date once per run,
// so a stale local database fails here, loudly, rather than in a vague query.
func connectTestDB(t *testing.T) *database.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://fintech:fintech@localhost:5432/fintech_test?sslmode=disable"
	}
	db, err := database.Connect(context.Background(), dsn)
	if err != nil {
		t.Skipf("test database not available (make test-db): %v", err)
	}
	t.Cleanup(func() { db.Close() })
	var merr error
	migrateOnce.Do(func() { merr = rails.Migrate(context.Background(), db.DB, dsn) })
	if merr != nil {
		t.Fatalf("migrate rails: %v", merr)
	}
	return db
}

func setup(t *testing.T) env {
	t.Helper()
	db := connectTestDB(t)
	e := env{db: db, attempts: persistence.NewAttemptRepo(db.DB), decisions: persistence.NewDecisionRepo(db.DB)}
	e.store = adapters.NewStore(db, e.attempts, e.decisions)
	e.card = adapters.NewCardRail(e.store, 48*time.Hour)
	e.swift = adapters.NewSwiftRail(e.store, 72*time.Hour)
	e.raast = adapters.NewRTPRail(e.store, "raast", "PKR")
	e.sim = adapters.NewSimulator(e.store, map[string]bool{"swift": true})
	e.registry = adapters.NewRegistry(db, e.attempts, e.decisions, e.card, e.swift, e.raast)
	return e
}

var ctx = context.Background()

func initiate(t *testing.T, r ports.Rail, amount int64, currency string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if err := r.Initiate(ctx, ports.RailInitiateRequest{TransactionID: id, Amount: amount, Currency: currency, Kind: "payment"}); err != nil {
		t.Fatal(err)
	}
	return id
}

// decisions returns what the rail decided about a transaction's attempt.
func (e env) decided(t *testing.T, id uuid.UUID) []domain.Delivery {
	t.Helper()
	var ref string
	if err := e.db.QueryRowContext(ctx, `SELECT ref FROM rails.attempts WHERE transaction_id = $1`, id).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	ds, err := e.decisions.ByRefs(ctx, []string{ref})
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

func find(ds []domain.Delivery, kind domain.Kind, key string) *domain.Delivery {
	for i := range ds {
		if ds[i].Kind == kind && ds[i].Key == key {
			return &ds[i]
		}
	}
	return nil
}

func TestCard_InitiateRecordsAttemptWithNoDecision(t *testing.T) {
	e := setup(t)
	id := initiate(t, e.card, 1000, "PKR")
	if ds := e.decided(t, id); len(ds) != 0 {
		t.Fatalf("a card authorization is undecided until the network settles it, got %+v", ds)
	}
	// a retried Initiate is a no-op; one with another amount is refused
	if err := e.card.Initiate(ctx, ports.RailInitiateRequest{TransactionID: id, Amount: 1000, Currency: "PKR"}); err != nil {
		t.Fatalf("retry: %v", err)
	}
	err := e.card.Initiate(ctx, ports.RailInitiateRequest{TransactionID: id, Amount: 999, Currency: "PKR"})
	if !errors.Is(err, domain.ErrConflictingRetry) {
		t.Fatalf("want ErrConflictingRetry, got %v", err)
	}
}

func TestSimulator_SettleDecidesOnceForTheLedger(t *testing.T) {
	e := setup(t)
	id := initiate(t, e.card, 1000, "PKR")
	for range 2 {
		if err := e.sim.Settle(ctx, id); err != nil {
			t.Fatalf("settle is idempotent: %v", err)
		}
	}
	ds := e.decided(t, id)
	if len(ds) != 1 || ds[0].Kind != domain.KindSettle || ds[0].Verdict != domain.VerdictSettled || !ds[0].Delivered {
		t.Fatalf("want one delivered settle decision, got %+v", ds)
	}
	if err := e.card.Cancel(ctx, id); !errors.Is(err, ports.ErrRailAlreadyDecided) {
		t.Fatalf("cancel after settle: want ErrRailAlreadyDecided, got %v", err)
	}
	if err := e.sim.Bounce(ctx, id, "no"); !errors.Is(err, domain.ErrCannotBounce) {
		t.Fatalf("cards do not bounce, got %v", err)
	}
}

func TestCard_CancelBeforeSettleIsTheFate(t *testing.T) {
	e := setup(t)
	id := initiate(t, e.card, 1000, "PKR")
	for range 2 {
		if err := e.card.Cancel(ctx, id); err != nil {
			t.Fatalf("cancel is idempotent: %v", err)
		}
	}
	if err := e.sim.Settle(ctx, id); !errors.Is(err, domain.ErrWrongState) {
		t.Fatalf("a cancelled authorization never settles, got %v", err)
	}
	ds := e.decided(t, id)
	if len(ds) != 1 || ds[0].Kind != domain.KindCancel {
		t.Fatalf("want only the cancel decision, got %+v", ds)
	}
}

func TestCard_RefundsAreDecisionsEvenWhenRefused(t *testing.T) {
	e := setup(t)
	id := initiate(t, e.card, 1000, "PKR")

	// before settlement there is nothing to refund: a bounced refund, not an error
	if err := e.card.Reverse(ctx, id, "early", 100); err != nil {
		t.Fatal(err)
	}
	must(t, e.sim.Settle(ctx, id))
	must(t, e.card.Reverse(ctx, id, "r1", 600))
	must(t, e.card.Reverse(ctx, id, "r1", 600)) // a retry
	must(t, e.card.Reverse(ctx, id, "r2", 500)) // 600 + 500 > 1000
	must(t, e.card.Reverse(ctx, id, "r3", 400))

	ds := e.decided(t, id)
	for key, want := range map[string]domain.Verdict{"early": domain.VerdictBounced, "r1": domain.VerdictSettled, "r2": domain.VerdictBounced, "r3": domain.VerdictSettled} {
		d := find(ds, domain.KindRefund, key)
		if d == nil || d.Verdict != want || !d.Delivered {
			t.Fatalf("refund %s: want delivered %s, got %+v", key, want, d)
		}
	}
	if err := e.card.Reverse(ctx, id, "r1", 599); !errors.Is(err, domain.ErrConflictingRetry) {
		t.Fatalf("a retry with another amount: want ErrConflictingRetry, got %v", err)
	}
}

func TestCard_ConcurrentSettleAndCancelOneWins(t *testing.T) {
	e := setup(t)
	id := initiate(t, e.card, 1000, "PKR")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() { defer wg.Done(); errs[0] = e.sim.Settle(ctx, id) }()
	go func() { defer wg.Done(); errs[1] = e.card.Cancel(ctx, id) }()
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("exactly one must win: settle %v, cancel %v", errs[0], errs[1])
	}
	if ds := e.decided(t, id); len(ds) != 1 {
		t.Fatalf("one fate, got %+v", ds)
	}
}

func TestSwift_BouncesOnlyWhenTheBankSaysSo(t *testing.T) {
	e := setup(t)
	ok, bad := initiate(t, e.swift, 1099, "USD"), initiate(t, e.swift, 1000, "USD")
	must(t, e.sim.Settle(ctx, ok))
	must(t, e.sim.Bounce(ctx, bad, "beneficiary account closed"))
	must(t, e.sim.Bounce(ctx, bad, "beneficiary account closed"))
	if d := e.decided(t, bad); len(d) != 1 || d[0].Verdict != domain.VerdictBounced || *d[0].Reason != "beneficiary account closed" {
		t.Fatalf("want the bounce with its reason, got %+v", d)
	}
	if err := e.swift.Cancel(ctx, ok); !errors.Is(err, domain.ErrCannotCancel) {
		t.Fatalf("got %v", err)
	}
	if err := e.swift.Reverse(ctx, ok, "k", 1); !errors.Is(err, domain.ErrNotReversible) {
		t.Fatalf("got %v", err)
	}
}

func TestRTP_DecidesAsItAccepts(t *testing.T) {
	e := setup(t)
	ok, wrong := initiate(t, e.raast, 500, "PKR"), initiate(t, e.raast, 500, "USD")
	if d := e.decided(t, ok); len(d) != 1 || d[0].Verdict != domain.VerdictSettled || !d[0].Delivered {
		t.Fatalf("want a delivered settle, got %+v", d)
	}
	if d := e.decided(t, wrong); len(d) != 1 || d[0].Verdict != domain.VerdictBounced {
		t.Fatalf("a currency the rail does not carry bounces, got %+v", d)
	}
}

func TestDeliveries_FailureBacksOffAndAckEndsIt(t *testing.T) {
	e := setup(t)
	id := initiate(t, e.raast, 700, "PKR")
	claim := func(at time.Time) *ports.Outcome {
		got, err := e.registry.ClaimDue(ctx, at, time.Minute, 1000)
		must(t, err)
		for i := range got {
			if got[i].TransactionID == id {
				return &got[i]
			}
		}
		return nil
	}
	var now time.Time
	must(t, e.db.QueryRowContext(ctx, `SELECT now()`).Scan(&now))
	o := claim(now)
	if o == nil || o.Decision != ports.DecisionSettled {
		t.Fatalf("want the settle claimed, got %+v", o)
	}
	if claim(now) != nil {
		t.Fatal("a leased delivery is not claimed twice")
	}
	must(t, e.registry.RecordFailure(ctx, *o, errors.New("boom")))
	if claim(now) != nil {
		t.Fatal("a failed delivery backs off")
	}
	if o = claim(now.Add(2 * time.Minute)); o == nil {
		t.Fatal("after the backoff it is claimed again")
	}
	must(t, e.registry.MarkApplied(ctx, *o))
	if claim(now.Add(time.Hour)) != nil {
		t.Fatal("an applied delivery is never claimed again")
	}
}

func TestRailFactsAreAppendOnly(t *testing.T) {
	e := setup(t)
	id := initiate(t, e.raast, 300, "PKR")
	for _, q := range []string{
		`UPDATE rails.attempts SET amount = 1 WHERE transaction_id = $1`,
		`DELETE FROM rails.attempts WHERE transaction_id = $1`,
		`UPDATE rails.decisions SET amount = 1 WHERE ref = (SELECT ref FROM rails.attempts WHERE transaction_id = $1)`,
	} {
		if _, err := e.db.ExecContext(ctx, q, id); err == nil {
			t.Fatalf("%s: want refused", q)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
