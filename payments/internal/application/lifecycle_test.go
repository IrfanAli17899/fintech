package application_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	ledgercodes "github.com/irfanali17899/fintech/ledger/codes"
	"github.com/irfanali17899/fintech/payments/codes"
	"github.com/irfanali17899/fintech/payments/internal/application"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

// settled creates a card top-up and has the rail settle it.
func (f fixture) settled(t *testing.T, clearing, customer uuid.UUID, amount int64) *domain.Intent {
	t.Helper()
	p := f.create(t, topup(clearing, customer, amount))
	f.relayAll(t, f.svc, time.Now())
	must(t, f.sim.Settle(f.ctx, p.ID))
	f.applyAll(t, f.svc, time.Now())
	if got := f.payment(t, p.ID); got.Status != domain.StatusSettled {
		t.Fatalf("payment not settled: %+v", got)
	}
	return f.payment(t, p.ID)
}

func (f fixture) posted(t *testing.T, id uuid.UUID) (posted, pendingOut int64) {
	t.Helper()
	b, err := f.ledger.Balance(f.ctx, id)
	must(t, err)
	return b.Posted, b.PendingOut
}

// ---- refunds ----

func TestRefund_SettlesThroughTheRail(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.settled(t, clearing, ali, 5000)

	key := uuid.NewString()
	r, replayed, err := f.svc.Refund(f.ctx, key, p.ID, 2000)
	must(t, err)
	if replayed || r.Status != domain.StatusProcessing || r.Kind != domain.KindRefund || *r.ParentIntentID != p.ID ||
		r.DebitAccount != ali || r.CreditAccount != clearing {
		t.Fatalf("refund: %+v", r)
	}
	if posted, out := f.posted(t, ali); posted != 5000 || out != 2000 {
		t.Fatalf("ali while the refund is pending: posted %d, pending out %d", posted, out)
	}

	f.applyAll(t, f.svc, time.Now())
	if got := f.payment(t, r.ID); got.Status != domain.StatusSettled {
		t.Fatalf("refund: %+v", got)
	}
	if posted, out := f.posted(t, ali); posted != 3000 || out != 0 {
		t.Fatalf("ali after the refund: posted %d, pending out %d", posted, out)
	}
	again, replayed, err := f.svc.Refund(f.ctx, key, p.ID, 2000)
	must(t, err)
	if !replayed || again.ID != r.ID || again.Status != domain.StatusSettled {
		t.Fatalf("replay: replayed %v, %+v", replayed, again)
	}
	if _, _, err := f.svc.Refund(f.ctx, key, p.ID, 1000); !errdefs.Is(err, codes.IdempotencyKeyReused) {
		t.Fatalf("same key, other amount: want IDEMPOTENCY_KEY_REUSED, got %v", err)
	}
	if got := f.payment(t, p.ID); got.Status != domain.StatusSettled {
		t.Fatalf("a refund changed the payment it refunds: %+v", got)
	}
}

func TestRefund_TheRailRefusingItReleasesTheMoney(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.settled(t, clearing, ali, 5000)
	r, _, err := f.svc.Refund(f.ctx, uuid.NewString(), p.ID, 3000)
	must(t, err)

	// a refund issued at the rail behind payments' back leaves too little
	rail, _ := f.reg.Get("card")
	must(t, rail.Reverse(f.ctx, p.ID, "outside", 4000))
	f.applyAll(t, f.svc, time.Now())

	got := f.payment(t, r.ID)
	if got.Status != domain.StatusFailed || got.Reason != "bounced: refund of 3000 after 4000 of 5000" {
		t.Fatalf("refund: %+v", got)
	}
	if posted, out := f.posted(t, ali); posted != 5000 || out != 0 {
		t.Fatalf("ali: posted %d, pending out %d", posted, out)
	}
}

func TestRefund_MoreThanWasPaidFails(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.settled(t, clearing, ali, 1000)
	_, _, err := f.svc.Refund(f.ctx, uuid.NewString(), p.ID, 700)
	must(t, err)

	r, _, err := f.svc.Refund(f.ctx, uuid.NewString(), p.ID, 400)
	must(t, err)
	if r.Status != domain.StatusFailed || r.Reason != ledgercodes.ReversalExceedsOriginal || r.LedgerTransactionID != nil {
		t.Fatalf("second refund: %+v", r)
	}
	if n := f.commands(t, r.ID); n != 0 {
		t.Fatalf("a refused refund queued %d initiates", n)
	}
}

func TestRefund_Refusals(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	waiting := f.create(t, topup(clearing, ali, 100))
	raast := f.create(t, onRail(topup(clearing, ali, 100), "raast"))
	f.applyAll(t, f.svc, time.Now())
	settled := f.settled(t, clearing, ali, 100)
	refund, _, err := f.svc.Refund(f.ctx, uuid.NewString(), settled.ID, 50)
	must(t, err)
	f.applyAll(t, f.svc, time.Now())

	for name, c := range map[string]struct {
		id   uuid.UUID
		code string
	}{
		"not settled yet": {waiting.ID, codes.PaymentNotSettled},
		"instant rail":    {raast.ID, codes.RailNotReversible},
		"a refund itself": {refund.ID, codes.PaymentNotRefundable},
		"no such payment": {uuid.New(), codes.PaymentNotFound},
	} {
		if _, _, err := f.svc.Refund(f.ctx, uuid.NewString(), c.id, 10); !errdefs.Is(err, c.code) {
			t.Errorf("%s: want %s, got %v", name, c.code, err)
		}
	}
	in := topup(clearing, ali, 100)
	in.Kind = domain.KindRefund
	if _, _, err := f.svc.Create(f.ctx, in); !errdefs.Is(err, codes.KindReserved) {
		t.Fatalf("create a refund directly: want KIND_RESERVED, got %v", err)
	}
}

// ---- cancel and expiry ----

func (f fixture) cancels(t *testing.T, id uuid.UUID) int {
	t.Helper()
	var n int
	must(t, f.db.QueryRowContext(f.ctx,
		`SELECT count(*) FROM payments.rail_commands WHERE intent_id = $1 AND command = 'cancel'`, id).Scan(&n))
	return n
}

func TestCancel_TheRailWithdrawsIt(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.create(t, topup(clearing, ali, 800))
	f.relayAll(t, f.svc, time.Now())

	for range 2 {
		got, err := f.svc.Cancel(f.ctx, p.ID)
		must(t, err)
		if got.Status != domain.StatusProcessing {
			t.Fatalf("cancel answers before the rail decides: %+v", got)
		}
	}
	if n := f.cancels(t, p.ID); n != 1 {
		t.Fatalf("cancel commands = %d, want 1", n)
	}
	f.applyAll(t, f.svc, time.Now())

	if got := f.payment(t, p.ID); got.Status != domain.StatusCancelled || got.Reason != "cancelled at rail" {
		t.Fatalf("payment: %+v", got)
	}
	if h := f.hold(t, p); h.Status != "voided" {
		t.Fatalf("hold: %s", h.Status)
	}
	if got, err := f.svc.Cancel(f.ctx, p.ID); err != nil || got.Status != domain.StatusCancelled {
		t.Fatalf("cancelling a cancelled payment: %+v %v", got, err)
	}
}

func TestCancel_TooLateTheRailsDecisionStands(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.create(t, topup(clearing, ali, 800))
	f.relayAll(t, f.svc, time.Now())
	must(t, f.sim.Settle(f.ctx, p.ID)) // decided, not yet applied

	_, err := f.svc.Cancel(f.ctx, p.ID)
	must(t, err)
	f.applyAll(t, f.svc, time.Now())

	if got := f.payment(t, p.ID); got.Status != domain.StatusSettled {
		t.Fatalf("payment: %+v", got)
	}
	if !f.sentCommand(t, p.ID, "cancel") {
		t.Fatal("a cancel the rail had already decided is done, not retried")
	}
	if _, err := f.svc.Cancel(f.ctx, p.ID); !errdefs.Is(err, codes.PaymentNotCancellable) {
		t.Fatalf("cancel a settled payment: want PAYMENT_NOT_CANCELLABLE, got %v", err)
	}
}

func TestCancel_ARailThatCannotIsRefused(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.create(t, onRail(topup(clearing, ali, 800), "swift"))
	if _, err := f.svc.Cancel(f.ctx, p.ID); !errdefs.Is(err, codes.RailCannotCancel) {
		t.Fatalf("want RAIL_CANNOT_CANCEL, got %v", err)
	}
}

func (f fixture) sentCommand(t *testing.T, id uuid.UUID, command string) bool {
	t.Helper()
	var sent bool
	must(t, f.db.QueryRowContext(f.ctx,
		`SELECT sent_at IS NOT NULL FROM payments.rail_commands WHERE intent_id = $1 AND command = $2`, id, command).Scan(&sent))
	return sent
}

func TestExpire_AskTheRailToCancelAfterItsDelayAndGrace(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	card := f.create(t, topup(clearing, ali, 600))
	swift := f.create(t, onRail(topup(clearing, ali, 600), "swift"))
	f.relayAll(t, f.svc, time.Now())
	rail, _ := f.reg.Get("card")
	due := card.CreatedAt.Add(rail.Properties().SettlementDelay + 48*time.Hour)

	_, err := f.svc.Expire(f.ctx, due.Add(-time.Minute), 2)
	must(t, err)
	if n := f.cancels(t, card.ID); n != 0 {
		t.Fatal("cancelled before the rail's delay and grace ran out")
	}
	_, err = f.svc.Expire(f.ctx, due.Add(time.Minute), 2) // a small page: every page is walked
	must(t, err)
	if f.cancels(t, card.ID) != 1 || f.cancels(t, swift.ID) != 0 {
		t.Fatalf("cancels: card %d, swift %d; want 1 and 0", f.cancels(t, card.ID), f.cancels(t, swift.ID))
	}
	_, err = f.svc.Expire(f.ctx, time.Now().AddDate(1, 0, 0), 200) // long past swift's own delay too
	must(t, err)
	if n := f.cancels(t, swift.ID); n != 0 {
		t.Fatal("a rail that cannot cancel was asked to")
	}
	f.applyAll(t, f.svc, time.Now())
	if got := f.payment(t, card.ID); got.Status != domain.StatusCancelled {
		t.Fatalf("card: %+v", got)
	}
	if got := f.payment(t, swift.ID); got.Status != domain.StatusProcessing {
		t.Fatalf("swift: %+v", got)
	}
}

// ---- crash matrix, rows 1-2, finished by the repair job ----

func TestRepair_FinishesWhatACrashLeft(t *testing.T) {
	for name, afterCommit := range map[string]bool{"before the hold": false, "after the hold": true} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			clearing, ali := f.accounts(t)
			svc := f.with(t, &crashingLedger{Ledger: f.ledger, afterCommit: afterCommit}, f.reg)
			in := topup(clearing, ali, 900)
			if _, _, err := svc.Create(f.ctx, in); !errors.Is(err, errCrash) {
				t.Fatalf("want the crash, got %v", err)
			}
			var id uuid.UUID
			must(t, f.db.QueryRowContext(f.ctx, `SELECT id FROM payments.intents WHERE idempotency_key = $1`, in.IdempotencyKey).Scan(&id))

			_, err := f.svc.Repair(f.ctx, time.Now(), 50)
			must(t, err)
			if got := f.payment(t, id); got.Status != domain.StatusRequested {
				t.Fatalf("repair must leave a fresh intent to its request: %s", got.Status)
			}
			_, err = f.svc.Repair(f.ctx, time.Now().Add(time.Minute), 50)
			must(t, err)
			if got := f.payment(t, id); got.Status != domain.StatusProcessing {
				t.Fatalf("after repair: %s", got.Status)
			}
			if f.holds(t, id) != 1 || f.commands(t, id) != 1 {
				t.Fatalf("holds %d, commands %d: want one of each", f.holds(t, id), f.commands(t, id))
			}
		})
	}
}

// ---- concurrency ----

func TestOutcomes_TwoWorkersApplyEachOnce(t *testing.T) {
	f := setup(t)
	f.drain(t)
	clearing, ali := f.accounts(t)
	var ps []*domain.Intent
	for range 12 {
		ps = append(ps, f.create(t, topup(clearing, ali, 100)))
	}
	f.relayAll(t, f.svc, time.Now())
	for _, p := range ps {
		must(t, f.sim.Settle(f.ctx, p.ID))
	}

	workers := []*application.Service{f.svc, f.with(t, f.ledger, f.reg)}
	stats := make([]application.OutcomeStats, len(workers))
	errs := make([]error, len(workers))
	var wg sync.WaitGroup
	for n, w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				st, err := w.ApplyOutcomes(f.ctx, time.Now(), 3)
				stats[n].Claimed += st.Claimed
				stats[n].Settled += st.Settled
				if err != nil || st.Claimed == 0 {
					errs[n] = err
					return
				}
			}
		}()
	}
	wg.Wait()
	must(t, errors.Join(errs...))

	if got := stats[0].Settled + stats[1].Settled; got != len(ps) {
		t.Fatalf("settled %d + %d, want %d in all", stats[0].Settled, stats[1].Settled, len(ps))
	}
	for _, p := range ps {
		var closes int
		must(t, f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM ledger.transactions WHERE parent_id = $1`, *p.LedgerTransactionID).Scan(&closes))
		if got := f.payment(t, p.ID); got.Status != domain.StatusSettled || closes != 1 {
			t.Fatalf("payment %s: %s with %d closing rows", p.ID, got.Status, closes)
		}
	}
	if posted, _ := f.posted(t, ali); posted != int64(100*len(ps)) {
		t.Fatalf("ali posted %d", posted)
	}
}
