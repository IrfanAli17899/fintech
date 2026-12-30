package application_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger"
	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	ledgercodes "github.com/irfanali17899/fintech/ledger/codes"
	"github.com/irfanali17899/fintech/payments"
	"github.com/irfanali17899/fintech/payments/codes"
	"github.com/irfanali17899/fintech/payments/internal/application"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/payments/internal/persistence"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/rails"
)

var migrateOnce sync.Once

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
	migrateOnce.Do(func() {
		ctx := context.Background()
		for _, m := range []func(context.Context, *database.DB, string) error{
			func(ctx context.Context, db *database.DB, dsn string) error { return ledger.Migrate(ctx, db.DB, dsn) },
			func(ctx context.Context, db *database.DB, dsn string) error { return rails.Migrate(ctx, db.DB, dsn) },
			func(ctx context.Context, db *database.DB, dsn string) error { return payments.Migrate(ctx, db.DB, dsn) },
		} {
			if merr = m(ctx, db, dsn); merr != nil {
				return
			}
		}
	})
	if merr != nil {
		t.Fatalf("migrate: %v", merr)
	}
	return db
}

type fixture struct {
	ctx    context.Context
	db     *database.DB
	ledger ledgerapi.Ledger
	reg    ports.RailRegistry
	sim    rails.Simulator
	svc    *application.Service
}

func setup(t *testing.T) fixture {
	t.Helper()
	db := connectTestDB(t)
	m := rails.New(db)
	f := fixture{ctx: context.Background(), db: db, ledger: ledger.New(db).API(), reg: m.Registry(), sim: m.Simulator()}
	f.svc = f.with(t, f.ledger, f.reg)
	return f
}

// with builds a service over other parts, to put a fault between two steps.
func (f fixture) with(t *testing.T, l ledgerapi.Ledger, reg ports.RailRegistry) *application.Service {
	svc := application.NewService(persistence.NewIntentRepo(f.db), persistence.NewRailCommandRepo(f.db), l, reg)
	t.Cleanup(func() { svc.Close() })
	return svc
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f fixture) account(t *testing.T, owner, typ string) uuid.UUID {
	t.Helper()
	a, err := f.ledger.CreateAccount(f.ctx, ledgerapi.CreateAccount{
		OwnerType: owner, OwnerID: uuid.NewString(), Currency: "PKR", Type: typ,
	})
	must(t, err)
	return a.ID
}

// clearing is a rail's settlement account at the bank; customer is a wallet.
func (f fixture) accounts(t *testing.T) (clearing, customer uuid.UUID) {
	return f.account(t, "system", "asset"), f.account(t, "customer", "liability")
}

func topup(clearing, customer uuid.UUID, amount int64) domain.Intent {
	return domain.Intent{
		IdempotencyKey: uuid.NewString(), Rail: "card", Kind: "topup", Amount: amount,
		DebitAccount: clearing, CreditAccount: customer,
	}
}

// holds counts the ledger transactions placed for a payment, however many
// times it was retried.
func (f fixture) holds(t *testing.T, id uuid.UUID) int {
	t.Helper()
	var n int
	must(t, f.db.QueryRowContext(f.ctx,
		`SELECT count(*) FROM ledger.transactions WHERE metadata->>'payment_id' = $1`, id.String()).Scan(&n))
	return n
}

func (f fixture) commands(t *testing.T, id uuid.UUID) int {
	t.Helper()
	var n int
	must(t, f.db.QueryRowContext(f.ctx,
		`SELECT count(*) FROM payments.rail_commands WHERE intent_id = $1 AND command = 'initiate'`, id).Scan(&n))
	return n
}

func TestCreate_PlacesAManagedHoldAndQueuesTheRail(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)

	p, replayed, err := f.svc.Create(f.ctx, topup(clearing, ali, 5000))
	must(t, err)
	if replayed || p.Status != domain.StatusProcessing || p.Currency != "PKR" || p.LedgerTransactionID == nil {
		t.Fatalf("payment: %+v", p)
	}
	h, err := f.ledger.GetTransaction(f.ctx, *p.LedgerTransactionID)
	must(t, err)
	if h.Status != "pending" || h.ManagedBy != application.Module {
		t.Fatalf("hold: status %s, managed by %q", h.Status, h.ManagedBy)
	}
	if n := f.commands(t, p.ID); n != 1 {
		t.Fatalf("initiate commands = %d, want 1", n)
	}
	b, err := f.ledger.Balance(f.ctx, ali)
	must(t, err)
	if b.PendingIn != 5000 || b.Posted != 0 {
		t.Fatalf("ali: %+v", b)
	}
}

func TestCreate_ReplayReturnsThePaymentAsItStands(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	in := topup(clearing, ali, 700)

	first, _, err := f.svc.Create(f.ctx, in)
	must(t, err)
	again, replayed, err := f.svc.Create(f.ctx, in)
	must(t, err)
	if !replayed || again.ID != first.ID || again.Status != domain.StatusProcessing {
		t.Fatalf("replay: replayed %v, %+v", replayed, again)
	}
	if f.holds(t, first.ID) != 1 || f.commands(t, first.ID) != 1 {
		t.Fatal("a replay placed a second hold or command")
	}
}

func TestCreate_KeyReusedForADifferentPaymentIsRefused(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	in := topup(clearing, ali, 700)
	_, _, err := f.svc.Create(f.ctx, in)
	must(t, err)

	in.Amount = 701
	_, _, err = f.svc.Create(f.ctx, in)
	if !errdefs.Is(err, codes.IdempotencyKeyReused) {
		t.Fatalf("want IDEMPOTENCY_KEY_REUSED, got %v", err)
	}
}

func TestCreate_ARefusalFromTheLedgerFailsThePayment(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	payout := topup(ali, clearing, 100) // ali has nothing to pay out
	payout.Kind = "payout"

	p, _, err := f.svc.Create(f.ctx, payout)
	must(t, err)
	if p.Status != domain.StatusFailed || p.Reason != ledgercodes.InsufficientFunds || p.LedgerTransactionID != nil {
		t.Fatalf("payment: %+v", p)
	}
	if f.commands(t, p.ID) != 0 {
		t.Fatal("a failed payment reached the rail outbox")
	}
	again, replayed, err := f.svc.Create(f.ctx, payout)
	must(t, err)
	if !replayed || again.Status != domain.StatusFailed {
		t.Fatalf("replay of a failed payment: %+v", again)
	}
}

func TestCreate_UnknownAccountRecordsNothing(t *testing.T) {
	f := setup(t)
	_, ali := f.accounts(t)
	in := topup(uuid.New(), ali, 100)

	_, _, err := f.svc.Create(f.ctx, in)
	if !errdefs.Is(err, ledgercodes.AccountNotFound) {
		t.Fatalf("want ACCOUNT_NOT_FOUND, got %v", err)
	}
	var n int
	must(t, f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM payments.intents WHERE idempotency_key = $1`, in.IdempotencyKey).Scan(&n))
	if n != 0 {
		t.Fatal("an intent was recorded for a request the ledger cannot serve")
	}
}

// ---- crash matrix: a crash between two steps is finished by a retry ----

// crashingLedger fails Post once, before or after the ledger commits.
type crashingLedger struct {
	ledgerapi.Ledger
	afterCommit bool
	crashed     bool
}

var errCrash = errors.New("process died")

func (c *crashingLedger) Post(ctx context.Context, cmd ledgerapi.PostTransaction) (ledgerapi.Result, error) {
	if c.crashed {
		return c.Ledger.Post(ctx, cmd)
	}
	c.crashed = true
	if !c.afterCommit {
		return ledgerapi.Result{}, errCrash
	}
	if _, err := c.Ledger.Post(ctx, cmd); err != nil {
		return ledgerapi.Result{}, err
	}
	return ledgerapi.Result{}, errCrash
}

func TestCrash_BeforeTheHold_ARetryPlacesIt(t *testing.T) {
	testCrashAroundHold(t, false)
}

func TestCrash_AfterTheHold_ARetryFindsTheSameHold(t *testing.T) {
	testCrashAroundHold(t, true)
}

func testCrashAroundHold(t *testing.T, afterCommit bool) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	in := topup(clearing, ali, 900)
	svc := f.with(t, &crashingLedger{Ledger: f.ledger, afterCommit: afterCommit}, f.reg)

	if _, _, err := svc.Create(f.ctx, in); !errors.Is(err, errCrash) {
		t.Fatalf("want the crash, got %v", err)
	}
	var id uuid.UUID
	must(t, f.db.QueryRowContext(f.ctx, `SELECT id FROM payments.intents WHERE idempotency_key = $1`, in.IdempotencyKey).Scan(&id))
	p, err := f.svc.Get(f.ctx, id)
	must(t, err)
	if p.Status != domain.StatusRequested {
		t.Fatalf("after the crash: %s, want requested", p.Status)
	}

	p, replayed, err := svc.Create(f.ctx, in)
	must(t, err)
	if !replayed || p.Status != domain.StatusProcessing {
		t.Fatalf("retry: replayed %v, %+v", replayed, p)
	}
	if f.holds(t, id) != 1 || f.commands(t, id) != 1 {
		t.Fatalf("holds %d, commands %d: want exactly one of each", f.holds(t, id), f.commands(t, id))
	}
}

func TestBackstop_IntentsAreAppendOnly(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p, _, err := f.svc.Create(f.ctx, topup(clearing, ali, 100))
	must(t, err)

	for _, q := range []string{
		`UPDATE payments.intents SET amount = 1 WHERE id = $1`,
		`DELETE FROM payments.intent_holds WHERE intent_id = $1`,
	} {
		// the trigger refuses it, or the revoked grant does first
		_, err := f.db.ExecContext(f.ctx, q, p.ID)
		if err == nil || !(strings.Contains(err.Error(), "append-only") || strings.Contains(err.Error(), "permission denied")) {
			t.Fatalf("%s: want refusal, got %v", q, err)
		}
	}
}
