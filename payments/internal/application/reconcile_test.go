package application_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	ledgercodes "github.com/irfanali17899/fintech/ledger/codes"
	"github.com/irfanali17899/fintech/payments/internal/application"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/rails"
)

const day = 24 * time.Hour

// findings reconciles the whole shared database at `at` and keeps what is
// about the given payments or ledger transactions: earlier tests' leftovers
// are someone else's findings.
func (f fixture) findings(t *testing.T, at time.Time, page int, ids ...uuid.UUID) []domain.Finding {
	t.Helper()
	rep, err := f.svc.Reconcile(f.ctx, at, page)
	must(t, err)
	want := map[uuid.UUID]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []domain.Finding
	for _, fd := range rep.Findings {
		if want[fd.PaymentID] || want[fd.LedgerTransactionID] {
			out = append(out, fd)
		}
	}
	return out
}

func has(fs []domain.Finding, kind domain.FindingKind, reason string, id uuid.UUID) int {
	n := 0
	for _, fd := range fs {
		if fd.Kind == kind && fd.Reason == reason && (fd.PaymentID == id || fd.LedgerTransactionID == id) {
			n++
		}
	}
	return n
}

// orphanHold places a hold managed by payments that no payment knows of.
func (f fixture) orphanHold(t *testing.T, clearing, customer uuid.UUID, amount int64) uuid.UUID {
	t.Helper()
	res, err := f.ledger.Post(ledgerapi.AsModule(f.ctx, application.Module), ledgerapi.PostTransaction{
		IdempotencyKey: uuid.NewString(), Kind: "topup", Status: "pending", Managed: true,
		Entries: []ledgerapi.EntryInput{
			{AccountID: clearing, Amount: amount, Direction: "debit"},
			{AccountID: customer, Amount: amount, Direction: "credit"},
		},
	})
	must(t, err)
	return res.Transaction.ID
}

// heldBy records a payment whose hold is ledgerID, as if payments had placed
// it, without going near the ledger.
func (f fixture) heldBy(t *testing.T, clearing, customer uuid.UUID, amount int64, ledgerID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	must(t, f.db.QueryRowContext(f.ctx, `
		INSERT INTO payments.intents (idempotency_key, request_hash, rail, kind, amount, currency, debit_account, credit_account)
		VALUES ($1, 'x', 'card', 'topup', $2, 'PKR', $3, $4) RETURNING id`,
		uuid.NewString(), amount, clearing, customer).Scan(&id))
	_, err := f.db.ExecContext(f.ctx, `INSERT INTO payments.intent_holds (intent_id, ledger_transaction_id) VALUES ($1, $2)`, id, ledgerID)
	must(t, err)
	return id
}

func TestReconcile_HealthyPaymentsReportNothing(t *testing.T) {
	f := setup(t)
	f.drain(t)
	clearing, ali := f.accounts(t)
	settled := f.settled(t, clearing, ali, 5000)
	refund, _, err := f.svc.Refund(f.ctx, uuid.NewString(), settled.ID, 2000)
	must(t, err)

	bounced := f.create(t, onRail(topup(clearing, ali, 300), "swift"))
	cancelled := f.create(t, topup(clearing, ali, 400))
	waiting := f.create(t, topup(clearing, ali, 600))
	f.relayAll(t, f.svc, time.Now())
	must(t, f.sim.Bounce(f.ctx, bounced.ID, "no such account"))
	_, err = f.svc.Cancel(f.ctx, cancelled.ID)
	must(t, err)
	f.applyAll(t, f.svc, time.Now())
	f.applyAll(t, f.svc, time.Now())
	refused := f.create(t, topup(ali, clearing, 1_000_000)) // more than ali holds: the ledger refuses it

	if got := f.payment(t, refund.ID).Status; got != domain.StatusSettled {
		t.Fatalf("refund %s", got)
	}
	_, err = f.sim.Statement(f.ctx, "card")
	must(t, err)

	ids := []uuid.UUID{settled.ID, refund.ID, bounced.ID, cancelled.ID, waiting.ID, refused.ID}
	for _, page := range []int{1, 3, 500} {
		if fs := f.findings(t, time.Now().Add(time.Hour), page, ids...); len(fs) != 0 {
			t.Fatalf("page %d: %+v", page, fs)
		}
	}
}

func TestReconcile_LedgerAndPaymentsDisagree(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)

	orphan := f.orphanHold(t, clearing, ali, 700)
	missing := f.heldBy(t, clearing, ali, 800, uuid.Must(uuid.NewV7()))
	short := f.heldBy(t, clearing, ali, 500, f.orphanHold(t, clearing, ali, 999))

	early := f.create(t, topup(clearing, ali, 900))
	_, err := f.ledger.Settle(ledgerapi.AsModule(f.ctx, application.Module),
		ledgerapi.Settle{IdempotencyKey: uuid.NewString(), TransactionID: *early.LedgerTransactionID})
	must(t, err)

	ids := []uuid.UUID{orphan, missing, short, early.ID}
	if fs := f.findings(t, time.Now(), 500, orphan); len(fs) != 0 {
		t.Fatalf("an orphan inside the grace is not reported yet: %+v", fs)
	}
	for _, page := range []int{2, 500} {
		fs := f.findings(t, time.Now().Add(time.Hour), page, ids...)
		if has(fs, domain.FindingLedgerOrphan, "", orphan) != 1 ||
			has(fs, domain.FindingLedger, domain.ReasonMissing, missing) != 1 ||
			has(fs, domain.FindingLedger, domain.ReasonAmountMismatch, short) != 1 ||
			has(fs, domain.FindingLedger, domain.ReasonStatus, early.ID) != 1 || len(fs) != 4 {
			t.Fatalf("page %d: %+v", page, fs)
		}
	}
}

// Ledger transactions and the holds payments recorded are walked together in
// ranges of ledger id. Each orphan and each missing hold is reported once,
// whichever page it falls on.
func TestReconcile_EveryRangeIsCoveredOnce(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	var orphans, missing []uuid.UUID
	for range 5 {
		orphans = append(orphans, f.orphanHold(t, clearing, ali, 100))
		missing = append(missing, f.heldBy(t, clearing, ali, 100, uuid.Must(uuid.NewV7())))
	}
	ids := append(append([]uuid.UUID{}, orphans...), missing...)
	for _, page := range []int{1, 2, 3, 7} {
		fs := f.findings(t, time.Now().Add(time.Hour), page, ids...)
		for i := range orphans {
			if has(fs, domain.FindingLedgerOrphan, "", orphans[i]) != 1 || has(fs, domain.FindingLedger, domain.ReasonMissing, missing[i]) != 1 {
				t.Fatalf("page %d, pair %d: %+v", page, i, fs)
			}
		}
		if len(fs) != len(ids) {
			t.Fatalf("page %d: %d findings, want %d: %+v", page, len(fs), len(ids), fs)
		}
	}
}

func TestReconcile_RailAndPaymentsDisagree(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	card, _ := f.reg.Get("card")

	stranger := uuid.New()
	must(t, card.Initiate(f.ctx, ports.RailInitiateRequest{IntentID: stranger, Amount: 100, Currency: "PKR", Kind: "topup"}))

	closed := f.create(t, topup(clearing, ali, 200))
	f.relayAll(t, f.svc, time.Now())
	_, err := f.db.ExecContext(f.ctx, `INSERT INTO payments.intent_results (intent_id, result, reason) VALUES ($1, 'failed', 'gave up')`, closed.ID)
	must(t, err)

	refunded := f.settled(t, clearing, ali, 400)
	must(t, card.Reverse(f.ctx, refunded.ID, uuid.NewString(), 100))

	// the refund ends failed here while the rail settles it
	disowned, _, err := f.svc.Refund(f.ctx, uuid.NewString(), f.settled(t, clearing, ali, 600).ID, 100)
	must(t, err)
	_, err = f.db.ExecContext(f.ctx, `INSERT INTO payments.intent_results (intent_id, result, reason) VALUES ($1, 'failed', 'gave up')`, disowned.ID)
	must(t, err)
	f.applyAll(t, f.svc, time.Now())

	unapplied := f.create(t, topup(clearing, ali, 300))
	f.relayAll(t, f.svc, time.Now())
	must(t, f.sim.Settle(f.ctx, unapplied.ID))

	unsent := f.create(t, topup(clearing, ali, 500))
	_, err = f.db.ExecContext(f.ctx, `UPDATE payments.rail_commands SET attempt_count = 10, last_error = 'rail down' WHERE intent_id = $1`, unsent.ID)
	must(t, err)

	ids := []uuid.UUID{stranger, closed.ID, unapplied.ID, refunded.ID, unsent.ID, disowned.ID}
	if fs := f.findings(t, time.Now(), 500, stranger, unapplied.ID); len(fs) != 0 {
		t.Fatalf("inside the grace: %+v", fs)
	}
	for _, page := range []int{2, 500} {
		fs := f.findings(t, time.Now().Add(time.Hour), page, ids...)
		if has(fs, domain.FindingOrphanAttempt, "", stranger) != 1 ||
			has(fs, domain.FindingRail, domain.ReasonClosedButLive, closed.ID) != 1 ||
			has(fs, domain.FindingLedger, domain.ReasonStatus, closed.ID) != 1 ||
			has(fs, domain.FindingUnapplied, "", unapplied.ID) != 1 ||
			has(fs, domain.FindingRail, domain.ReasonRefundOrphan, refunded.ID) != 1 ||
			has(fs, domain.FindingStuck, "", unsent.ID) != 1 ||
			has(fs, domain.FindingRail, domain.ReasonStatus, disowned.ID) != 1 ||
			has(fs, domain.FindingLedger, domain.ReasonStatus, disowned.ID) != 1 {
			t.Fatalf("page %d: %+v", page, fs)
		}
	}
	f.drain(t) // leave nothing for the next test to apply
}

func TestReconcile_OverdueOnlyWhenNothingWillChaseIt(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	swift := f.create(t, onRail(topup(clearing, ali, 100), "swift"))
	card := f.create(t, topup(clearing, ali, 200))
	paid := f.settled(t, clearing, ali, 300)
	refund, _, err := f.svc.Refund(f.ctx, uuid.NewString(), paid.ID, 100)
	must(t, err)
	f.relayAll(t, f.svc, time.Now())
	delay := func(rail string) time.Duration { r, _ := f.reg.Get(rail); return r.Properties().SettlementDelay }

	overdue := func(at time.Time, id uuid.UUID) bool {
		t.Helper()
		return has(f.findings(t, at, 500, id), domain.FindingOverdue, "", id) == 1
	}
	grace := 48 * time.Hour
	if overdue(swift.CreatedAt.Add(delay("swift")+grace-time.Minute), swift.ID) || !overdue(swift.CreatedAt.Add(delay("swift")+grace+time.Minute), swift.ID) {
		t.Fatal("swift cannot be withdrawn: overdue once its delay and the grace pass")
	}
	if overdue(card.CreatedAt.Add(delay("card")+grace+time.Minute), card.ID) || !overdue(card.CreatedAt.Add(delay("card")+2*grace+time.Minute), card.ID) {
		t.Fatal("card is asked to cancel first: overdue only when the cancel goes unanswered too")
	}
	if !overdue(refund.CreatedAt.Add(delay("card")+grace+time.Minute), refund.ID) {
		t.Fatal("a refund is never withdrawn: overdue once its delay and the grace pass")
	}
	f.drain(t)
}

// A settlement is expected on the first statement imported after it.
func TestReconcile_StatementBreaks(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.settled(t, clearing, ali, 1234)
	later := time.Now().Add(time.Hour)
	if fs := f.findings(t, later, 500, p.ID); len(fs) != 0 {
		t.Fatalf("no statement since it settled: %+v", fs)
	}

	ref := "BANK-" + uuid.NewString()
	must(t, f.sim.AddStatementLine(f.ctx, rails.StatementLine{Rail: "card", Ref: ref, Kind: "settle", Amount: 50, Currency: "PKR"}))
	rep, err := f.svc.Reconcile(f.ctx, later, 500)
	must(t, err)
	missing, unmatched := 0, 0
	for _, fd := range rep.Findings {
		if fd.Reason == domain.ReasonStatementMissing && fd.PaymentID == p.ID {
			missing++
		}
		if fd.Reason == domain.ReasonStatementUnmatched && strings.HasPrefix(fd.Detail, ref+":") {
			unmatched++
		}
	}
	if missing != 1 || unmatched != 1 {
		t.Fatalf("missing %d, unmatched %d: %+v", missing, unmatched, rep.Findings)
	}

	_, err = f.sim.Statement(f.ctx, "card")
	must(t, err)
	if fs := f.findings(t, later, 500, p.ID); len(fs) != 0 {
		t.Fatalf("after the statement: %+v", fs)
	}
}

// Two refunds racing on one payment: the ledger locks the payment's hold, so
// together they never send back more than was paid.
func TestRefund_ConcurrentRefundsCannotExceedThePayment(t *testing.T) {
	f := setup(t)
	clearing, ali := f.accounts(t)
	p := f.settled(t, clearing, ali, 5000)

	var wg sync.WaitGroup
	got := make([]*domain.Intent, 2)
	errs := make([]error, 2)
	for n := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[n], _, errs[n] = f.svc.Refund(f.ctx, uuid.NewString(), p.ID, 3000)
		}()
	}
	wg.Wait()
	must(t, errors.Join(errs...))
	var processing, refused int
	for _, r := range got {
		switch {
		case r.Status == domain.StatusProcessing:
			processing++
		case r.Status == domain.StatusFailed && r.Reason == ledgercodes.ReversalExceedsOriginal:
			refused++
		}
	}
	if processing != 1 || refused != 1 {
		t.Fatalf("refunds: %+v, %+v", got[0], got[1])
	}
	if posted, out := f.posted(t, ali); posted != 5000 || out != 3000 {
		t.Fatalf("ali: posted %d, pending out %d", posted, out)
	}
	f.drain(t)
}
