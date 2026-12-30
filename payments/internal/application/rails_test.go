package application_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/payments/codes"
	"github.com/irfanali17899/fintech/payments/internal/application"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

// relayAll sends every command due at `at`.
func (f fixture) relayAll(t *testing.T, svc *application.Service, at time.Time) {
	t.Helper()
	for {
		st, err := svc.RelayOutbox(f.ctx, at, 50)
		must(t, err)
		if st.Claimed < 50 {
			return
		}
	}
}

// applyAll relays, then applies every outcome due at `at`, across the whole
// shared database: earlier tests' leftovers included.
func (f fixture) applyAll(t *testing.T, svc *application.Service, at time.Time) application.OutcomeStats {
	t.Helper()
	f.relayAll(t, svc, at)
	var total application.OutcomeStats
	for {
		st, err := svc.ApplyOutcomes(f.ctx, at, 50)
		must(t, err)
		total.Claimed += st.Claimed
		total.Settled += st.Settled
		total.Bounced += st.Bounced
		total.Cancelled += st.Cancelled
		total.Failed += st.Failed
		total.Diverged += st.Diverged
		if st.Claimed < 50 {
			return total
		}
	}
}

// drain applies what earlier tests left due in the shared database, so a
// fault injected next hits this test's own outcome.
func (f fixture) drain(t *testing.T) {
	t.Helper()
	f.applyAll(t, f.svc, time.Now().Add(365*24*time.Hour))
}

func (f fixture) payment(t *testing.T, id uuid.UUID) *domain.Intent {
	t.Helper()
	p, err := f.svc.Get(f.ctx, id)
	must(t, err)
	return p
}

func (f fixture) hold(t *testing.T, p *domain.Intent) ledgerapi.Transaction {
	t.Helper()
	h, err := f.ledger.GetTransaction(f.ctx, *p.LedgerTransactionID)
	must(t, err)
	return h
}

func (f fixture) create(t *testing.T, in domain.Intent) *domain.Intent {
	t.Helper()
	p, _, err := f.svc.Create(f.ctx, in)
	must(t, err)
	return p
}

func onRail(in domain.Intent, rail string) domain.Intent {
	in.Rail = rail
	return in
}

func TestCreate_UnknownRailRecordsNothing(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	_, _, err := f.svc.Create(f.ctx, onRail(topup(clearing, ali, 100), "pigeon"))
	if !errdefs.Is(err, codes.UnknownRail) {
		t.Fatalf("want UNKNOWN_RAIL, got %v", err)
	}
}

func TestOutcomes_CardTopupSettles(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.create(t, topup(clearing, ali, 5000))

	f.relayAll(t, f.svc, time.Now())
	must(t, f.sim.Settle(f.ctx, p.ID))
	f.applyAll(t, f.svc, time.Now())

	if got := f.payment(t, p.ID); got.Status != domain.StatusSettled {
		t.Fatalf("payment: %+v", got)
	}
	if h := f.hold(t, p); h.Summary.Captured != 5000 || h.Summary.Remaining != 0 {
		t.Fatalf("hold: %+v", h.Summary)
	}
	b, err := f.ledger.Balance(f.ctx, ali)
	must(t, err)
	if b.Posted != 5000 || b.PendingIn != 0 {
		t.Fatalf("ali: %+v", b)
	}
}

func TestOutcomes_SwiftBounceFailsWithReason(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.create(t, onRail(topup(clearing, ali, 800), "swift"))

	f.relayAll(t, f.svc, time.Now())
	must(t, f.sim.Bounce(f.ctx, p.ID, "account closed"))
	f.applyAll(t, f.svc, time.Now())

	got := f.payment(t, p.ID)
	if got.Status != domain.StatusFailed || got.Reason != "bounced: account closed" {
		t.Fatalf("payment: %+v", got)
	}
	if h := f.hold(t, p); h.Status != "voided" || h.StatusReason != "bounced: account closed" {
		t.Fatalf("hold: %s %q", h.Status, h.StatusReason)
	}
	b, err := f.ledger.Balance(f.ctx, ali)
	must(t, err)
	if b.Posted != 0 || b.PendingIn != 0 {
		t.Fatalf("ali: %+v", b)
	}
}

func TestOutcomes_RTPDecidesOnItsOwn(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t) // PKR
	raast := f.create(t, onRail(topup(clearing, ali, 300), "raast"))
	sarie := f.create(t, onRail(topup(clearing, ali, 200), "sarie")) // carries SAR only

	f.applyAll(t, f.svc, time.Now())

	if got := f.payment(t, raast.ID); got.Status != domain.StatusSettled {
		t.Fatalf("raast: %+v", got)
	}
	if got := f.payment(t, sarie.ID); got.Status != domain.StatusFailed || got.Reason != "bounced: sarie only carries SAR" {
		t.Fatalf("sarie: %+v", got)
	}
}

// flakyRegistry fails the first Initiate calls of every rail it hands out,
// and the first MarkApplied acks.
type flakyRegistry struct {
	ports.RailRegistry
	initiateFails, ackFails int
}

type flakyRail struct {
	ports.Rail
	reg *flakyRegistry
}

var errDown = errors.New("connection refused")

func (r *flakyRegistry) Get(name string) (ports.Rail, bool) {
	rail, ok := r.RailRegistry.Get(name)
	if !ok {
		return nil, false
	}
	return flakyRail{Rail: rail, reg: r}, true
}

func (r flakyRail) Initiate(ctx context.Context, req ports.RailInitiateRequest) error {
	if r.reg.initiateFails > 0 {
		r.reg.initiateFails--
		return errDown
	}
	return r.Rail.Initiate(ctx, req)
}

func (r *flakyRegistry) MarkApplied(ctx context.Context, o ports.Outcome) error {
	if r.ackFails > 0 {
		r.ackFails--
		return errCrash
	}
	return r.RailRegistry.MarkApplied(ctx, o)
}

func (f fixture) sent(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var sent bool
	must(t, f.db.QueryRowContext(f.ctx,
		`SELECT sent_at IS NOT NULL FROM payments.rail_commands WHERE intent_id = $1 AND command = 'initiate'`, id).Scan(&sent))
	return sent
}

func TestRelay_RailFailureIsRetriedAfterBackoff(t *testing.T) {
	f := setup(t)
	f.drain(t)
	clearing, ali := f.accounts(t)
	svc := f.with(t, f.ledger, &flakyRegistry{RailRegistry: f.reg, initiateFails: 1})
	p, _, err := svc.Create(f.ctx, topup(clearing, ali, 100))
	must(t, err)

	f.relayAll(t, svc, time.Now())
	if f.sent(t, p.ID) {
		t.Fatal("a failed command is marked sent")
	}
	f.relayAll(t, svc, time.Now()) // still backing off
	if f.sent(t, p.ID) {
		t.Fatal("a command was retried inside its backoff")
	}
	f.relayAll(t, svc, time.Now().Add(5*time.Minute))
	if !f.sent(t, p.ID) {
		t.Fatal("after the backoff the relay sends it")
	}
}

// ---- crash matrix, rows 4-7 ----

// a crash after the rail was called but before the command was marked sent:
// the relay asks again, and the rail's idempotency keeps one attempt
func TestCrash_AfterTheRailCall_TheRailIsAskedAgain(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.create(t, topup(clearing, ali, 100))
	rail, _ := f.reg.Get("card")
	must(t, rail.Initiate(f.ctx, ports.RailInitiateRequest{IntentID: p.ID, Amount: 100, Currency: "PKR", Kind: "topup"}))

	f.relayAll(t, f.svc, time.Now())
	var attempts int
	must(t, f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM rails.attempts WHERE intent_id = $1`, p.ID).Scan(&attempts))
	if attempts != 1 || !f.sent(t, p.ID) {
		t.Fatalf("attempts %d, sent %v", attempts, f.sent(t, p.ID))
	}
}

// crashingCapture commits the ledger's capture, then fails as if the process
// died before payments recorded the result.
type crashingCapture struct {
	ledgerapi.Ledger
	crashed bool
}

func (c *crashingCapture) Capture(ctx context.Context, cmd ledgerapi.Capture) (ledgerapi.Result, error) {
	res, err := c.Ledger.Capture(ctx, cmd)
	if err != nil || c.crashed {
		return res, err
	}
	c.crashed = true
	return ledgerapi.Result{}, errCrash
}

func TestCrash_AfterTheLedgerSettles_TheRetryReplays(t *testing.T) {
	f := setup(t)
	f.drain(t)
	clearing, ali := f.accounts(t)
	svc := f.with(t, &crashingCapture{Ledger: f.ledger}, f.reg)
	p, _, err := svc.Create(f.ctx, topup(clearing, ali, 600))
	must(t, err)
	f.relayAll(t, svc, time.Now())
	must(t, f.sim.Settle(f.ctx, p.ID))

	f.applyAll(t, svc, time.Now())
	if got := f.payment(t, p.ID); got.Status != domain.StatusProcessing {
		t.Fatalf("after the crash: %s, want processing", got.Status)
	}
	f.applyAll(t, svc, time.Now().Add(5*time.Minute)) // past the backoff
	f.assertSettledOnce(t, p, 600)
}

func TestCrash_AfterTheResult_TheRedeliveryChangesNothing(t *testing.T) {
	f := setup(t)
	f.drain(t)
	clearing, ali := f.accounts(t)
	svc := f.with(t, f.ledger, &flakyRegistry{RailRegistry: f.reg, ackFails: 1})
	p, _, err := svc.Create(f.ctx, topup(clearing, ali, 700))
	must(t, err)
	f.relayAll(t, svc, time.Now())
	must(t, f.sim.Settle(f.ctx, p.ID))

	if _, err := svc.ApplyOutcomes(f.ctx, time.Now(), 50); !errors.Is(err, errCrash) {
		t.Fatalf("want the crash on the ack, got %v", err)
	}
	if got := f.payment(t, p.ID); got.Status != domain.StatusSettled {
		t.Fatalf("the result was recorded before the ack: %s", got.Status)
	}
	f.applyAll(t, svc, time.Now().Add(time.Hour)) // past the lease
	f.assertSettledOnce(t, p, 700)
}

func (f fixture) assertSettledOnce(t *testing.T, p *domain.Intent, amount int64) {
	t.Helper()
	if got := f.payment(t, p.ID); got.Status != domain.StatusSettled {
		t.Fatalf("payment: %+v", got)
	}
	kids := 0
	must(t, f.db.QueryRowContext(f.ctx,
		`SELECT count(*) FROM ledger.transactions WHERE parent_id = $1 AND relation = 'captures'`, *p.LedgerTransactionID).Scan(&kids))
	if kids != 1 {
		t.Fatalf("captures = %d, want 1", kids)
	}
	b, err := f.ledger.Balance(f.ctx, p.CreditAccount)
	must(t, err)
	if b.Posted != amount {
		t.Fatalf("credited %d, want %d", b.Posted, amount)
	}
}

func TestOutcomes_AnAttemptWithNoPaymentIsADivergence(t *testing.T) {
	f := setup(t)
	orphan := uuid.New()
	rail, _ := f.reg.Get("card")
	must(t, rail.Initiate(f.ctx, ports.RailInitiateRequest{IntentID: orphan, Amount: 100, Currency: "PKR", Kind: "topup"}))
	must(t, f.sim.Settle(f.ctx, orphan))

	if st := f.applyAll(t, f.svc, time.Now()); st.Diverged < 1 {
		t.Fatalf("stats: %+v", st)
	}
	if st := f.applyAll(t, f.svc, time.Now()); st.Claimed != 0 {
		t.Fatalf("a divergence is acked, not retried: %+v", st)
	}
}
