package application

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"

	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	ledgercodes "github.com/irfanali17899/fintech/ledger/codes"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

const (
	// reconcileGrace skips anything younger: a hold placed in the ledger whose
	// intent row has not committed yet, or an outcome inside its lease.
	reconcileGrace = 10 * time.Minute
	// stuckAfter failures, a command or outcome is reported; it is still retried.
	stuckAfter = 10
)

// Reconcile compares payments with the ledger, the rails with payments, and
// the bank's statements with the rails. Each side is read through its own api
// and paged by id; nothing joins across schemas. It reports and never changes
// anything. Records younger than reconcileGrace as of `at` are skipped.
func (s *Service) Reconcile(ctx context.Context, at time.Time, pageSize int) (*domain.ReconciliationReport, error) {
	ctx, span := tracer().Start(ctx, "reconcile")
	defer span.End()
	rep := &domain.ReconciliationReport{At: at}
	cutoff := at.Add(-reconcileGrace)

	for _, step := range []func(context.Context, *domain.ReconciliationReport, time.Time, int) error{
		s.reconcileLedger, s.reconcileRails, s.reconcileStuck, s.reconcileOverdue, s.reconcileStatements,
	} {
		if err := step(ctx, rep, cutoff, pageSize); err != nil {
			return nil, err
		}
	}
	span.SetAttributes(attribute.Int("findings", len(rep.Findings)),
		attribute.Int("ledger_transactions", rep.LedgerChecked), attribute.Int("attempts", rep.AttemptsChecked))
	s.tel.reconciled(ctx, rep)
	return rep, nil
}

// reconcileLedger walks the ledger's transactions managed by payments and the
// intents holding them together, in ranges of ledger id, so a hold missing on
// either side shows up.
func (s *Service) reconcileLedger(ctx context.Context, rep *domain.ReconciliationReport, cutoff time.Time, pageSize int) error {
	for after := uuid.Nil; ; {
		page, err := s.ledger.Transactions(ctx, ledgerapi.TransactionQuery{ManagedBy: Module, After: after, Limit: pageSize})
		if err != nil {
			return err
		}
		var through *uuid.UUID
		if page.More {
			through = &page.Transactions[len(page.Transactions)-1].ID
		}
		intents, err := s.intents.ByLedgerRange(ctx, after, through)
		if err != nil {
			return err
		}
		holding := make(map[uuid.UUID]*domain.Intent, len(intents))
		for _, i := range intents {
			holding[*i.LedgerTransactionID] = i
		}

		for _, t := range page.Transactions {
			rep.LedgerChecked++
			i, ok := holding[t.ID]
			delete(holding, t.ID)
			if !ok {
				if t.CreatedAt.Before(cutoff) {
					rep.Add(domain.Finding{Kind: domain.FindingLedgerOrphan, LedgerTransactionID: t.ID,
						Detail: fmt.Sprintf("ledger holds %d %s managed by payments with no payment", t.Total, t.Currency)})
				}
				continue
			}
			if err := s.checkHold(ctx, rep, i, t); err != nil {
				return err
			}
		}
		// intents whose hold the page did not list: the ledger may have
		// written it after the page was read, so ask once more
		for id, i := range holding {
			t, err := s.ledger.GetTransaction(ctx, id)
			if err != nil {
				if !errdefs.Is(err, ledgercodes.TransactionNotFound) {
					return err
				}
				rep.Add(domain.Finding{Kind: domain.FindingLedger, Reason: domain.ReasonMissing, Rail: i.Rail,
					PaymentID: i.ID, LedgerTransactionID: id, Detail: "payments placed a hold the ledger does not have"})
				continue
			}
			// a ledger transaction names no currency; its accounts do, and
			// the next run reads them through the page
			late := ledgerapi.TransactionState{ID: t.ID, Status: t.Status, Total: t.Summary.Total, Currency: i.Currency}
			if err := s.checkHold(ctx, rep, i, late); err != nil {
				return err
			}
		}

		if !page.More {
			return nil
		}
		after = *through
	}
}

// checkHold compares an intent with its ledger transaction. The ledger
// changes first and the intent follows, so a status that disagrees is read
// again, intent before ledger, before it is reported: a payment caught
// between its two writes is not a finding.
func (s *Service) checkHold(ctx context.Context, rep *domain.ReconciliationReport, i *domain.Intent, t ledgerapi.TransactionState) error {
	add := func(reason, detail string) {
		rep.Add(domain.Finding{Kind: domain.FindingLedger, Reason: reason, Rail: i.Rail, PaymentID: i.ID,
			LedgerTransactionID: t.ID, Detail: detail})
	}
	if t.Total != i.Amount {
		add(domain.ReasonAmountMismatch, fmt.Sprintf("payment is %d, ledger holds %d", i.Amount, t.Total))
	}
	if t.Currency != i.Currency {
		add(domain.ReasonCurrencyMismatch, fmt.Sprintf("payment is %s, ledger holds %s", i.Currency, t.Currency))
	}
	if t.Status == ledgerStatus(i.Status) {
		return nil
	}
	again, err := s.intents.Get(ctx, i.ID)
	if err != nil {
		return err
	}
	lt, err := s.ledger.GetTransaction(ctx, t.ID)
	if err != nil {
		return err
	}
	if lt.Status != ledgerStatus(again.Status) {
		add(domain.ReasonStatus, fmt.Sprintf("payment is %s, ledger transaction is %s", again.Status, lt.Status))
	}
	return nil
}

// ledgerStatus is what the ledger must say of a payment's hold.
func ledgerStatus(s domain.Status) string {
	switch s {
	case domain.StatusProcessing:
		return "pending"
	case domain.StatusSettled:
		return "posted"
	default:
		return "voided"
	}
}

// reconcileRails walks every rail attempt and its decisions against the
// payments they belong to. Attempts are read before intents: payments finishes
// an intent before it acks the decision, so an applied decision always finds
// its intent finished.
func (s *Service) reconcileRails(ctx context.Context, rep *domain.ReconciliationReport, cutoff time.Time, pageSize int) error {
	for after := ""; ; {
		page, err := s.rails.Attempts(ctx, after, pageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		intents, err := s.intents.ByIDs(ctx, intentIDsIn(page))
		if err != nil {
			return err
		}
		for _, a := range page {
			rep.AttemptsChecked++
			checkAttempt(rep, a, intents, cutoff)
		}
		if len(page) < pageSize {
			return nil
		}
		after = page[len(page)-1].Ref
	}
}

// intentIDsIn collects every intent a page refers to: the attempts' payments
// and the refunds named by refund decision keys.
func intentIDsIn(page []ports.AttemptRecord) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(page))
	for _, a := range page {
		ids = append(ids, a.IntentID)
		for _, o := range a.Outcomes {
			if id, err := uuid.Parse(o.Key); o.Kind == ports.OutcomeRefund && err == nil {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func checkAttempt(rep *domain.ReconciliationReport, a ports.AttemptRecord, intents map[uuid.UUID]*domain.Intent, cutoff time.Time) {
	add := func(kind domain.FindingKind, reason string, paymentID uuid.UUID, detail string) {
		rep.Add(domain.Finding{Kind: kind, Reason: reason, Rail: a.Rail, PaymentID: paymentID, Detail: a.Ref + ": " + detail})
	}
	i, ok := intents[a.IntentID]
	if !ok {
		if a.CreatedAt.Before(cutoff) {
			add(domain.FindingOrphanAttempt, "", a.IntentID, fmt.Sprintf("rail holds %d %s with no payment", a.Amount, a.Currency))
		}
		return
	}
	if a.Amount != i.Amount {
		add(domain.FindingRail, domain.ReasonAmountMismatch, i.ID, fmt.Sprintf("rail holds %d, payment is %d", a.Amount, i.Amount))
	}
	if a.Currency != i.Currency {
		add(domain.FindingRail, domain.ReasonCurrencyMismatch, i.ID, fmt.Sprintf("rail holds %s, payment is %s", a.Currency, i.Currency))
	}

	decided := false // the rail settled, bounced or withdrew the transfer
	for _, o := range a.Outcomes {
		decided = decided || o.Kind == ports.OutcomeSettle || (o.Kind == ports.OutcomeCancel && o.Decision == ports.DecisionCancelled)
	}
	if !decided && i.Status != domain.StatusProcessing {
		add(domain.FindingRail, domain.ReasonClosedButLive, i.ID, fmt.Sprintf("payment is %s but the rail can still settle it", i.Status))
	}

	for _, o := range a.Outcomes {
		if o.AttemptCount >= stuckAfter {
			add(domain.FindingStuck, "", i.ID, fmt.Sprintf("%s decision failed to apply %d times: %s", o.Kind, o.AttemptCount, o.LastError))
		}
		if !o.Applied && o.UpdatedAt.Before(cutoff) {
			add(domain.FindingUnapplied, "", i.ID, fmt.Sprintf("%s decided %s at %s, never applied", o.Kind, o.Decision, o.UpdatedAt.Format(time.RFC3339)))
		}

		subject, want := i, domain.Status("")
		switch {
		case o.Kind == ports.OutcomeSettle && o.Decision == ports.DecisionSettled:
			want = domain.StatusSettled
		case o.Kind == ports.OutcomeSettle && o.Decision == ports.DecisionBounced:
			want = domain.StatusFailed
		case o.Kind == ports.OutcomeCancel && o.Decision == ports.DecisionCancelled:
			want = domain.StatusCancelled
		case o.Kind == ports.OutcomeRefund:
			id, err := uuid.Parse(o.Key)
			r, found := intents[id]
			if err != nil || !found || r.ParentIntentID == nil || *r.ParentIntentID != i.ID {
				add(domain.FindingRail, domain.ReasonRefundOrphan, i.ID, fmt.Sprintf("rail refund %q names no refund of this payment", o.Key))
				continue
			}
			if o.Amount != r.Amount {
				add(domain.FindingRail, domain.ReasonAmountMismatch, r.ID, fmt.Sprintf("rail refund is %d, refund is %d", o.Amount, r.Amount))
			}
			subject, want = r, domain.StatusFailed
			if o.Decision == ports.DecisionSettled {
				want = domain.StatusSettled
			}
		}
		if want != "" && o.Applied && subject.Status != want {
			add(domain.FindingRail, domain.ReasonStatus, subject.ID, fmt.Sprintf("rail %s %s, payment is %s", o.Kind, o.Decision, subject.Status))
		}
	}
}

// reconcileStuck reports commands the relay keeps failing to send.
func (s *Service) reconcileStuck(ctx context.Context, rep *domain.ReconciliationReport, _ time.Time, _ int) error {
	stuck, err := s.commands.Stuck(ctx, stuckAfter)
	if err != nil {
		return err
	}
	for _, m := range stuck {
		rep.Add(domain.Finding{Kind: domain.FindingStuck, Rail: m.Rail, PaymentID: m.IntentID,
			Detail: fmt.Sprintf("%s for the rail failed %d times: %s", m.Command, m.AttemptCount, deref(m.LastError))})
	}
	return nil
}

// reconcileOverdue reports payments still waiting long past their rail's
// settlement delay. Expiry asks a rail that can cancel to withdraw a payment
// after cancelGrace; a rail that cannot, a refund (never cancelled), and a
// cancel the rail has not answered within a further cancelGrace are left for
// someone to chase.
func (s *Service) reconcileOverdue(ctx context.Context, rep *domain.ReconciliationReport, cutoff time.Time, pageSize int) error {
	now := cutoff.Add(reconcileGrace)
	return s.pages(ctx, pageSize, func(after uuid.UUID) ([]*domain.Intent, error) {
		return s.intents.Processing(ctx, now.Add(-cancelGrace), after, pageSize)
	}, func(i *domain.Intent) error {
		var props ports.RailProperties
		if rail, ok := s.rails.Get(i.Rail); ok {
			props = rail.Properties()
		}
		due := i.CreatedAt.Add(props.SettlementDelay + cancelGrace)
		why := "the rail cannot withdraw it"
		switch {
		case i.IsRefund():
			why = "a refund is never withdrawn"
		case props.CanCancel:
			due = due.Add(cancelGrace)
			why = "the rail has not answered the cancel"
		}
		if now.After(due) {
			rep.Add(domain.Finding{Kind: domain.FindingOverdue, Rail: i.Rail, PaymentID: i.ID,
				Detail: fmt.Sprintf("processing since %s; %s", i.CreatedAt.Format(time.RFC3339), why)})
		}
		return nil
	})
}

// reconcileStatements reports where the bank's statements and the rails'
// settled decisions disagree.
func (s *Service) reconcileStatements(ctx context.Context, rep *domain.ReconciliationReport, cutoff time.Time, _ int) error {
	breaks, err := s.rails.StatementBreaks(ctx, cutoff)
	if err != nil {
		return err
	}
	for _, b := range breaks {
		rep.Add(statementFinding(b))
	}
	return nil
}

func statementFinding(b ports.StatementBreak) domain.Finding {
	f := domain.Finding{Kind: domain.FindingStatement, Rail: b.Rail}
	if b.IntentID != nil {
		f.PaymentID = *b.IntentID
	}
	what := string(b.Kind)
	if b.Key != "" {
		what += " " + b.Key
	}
	switch b.Reason {
	case "unmatched":
		f.Reason, f.Detail = domain.ReasonStatementUnmatched, fmt.Sprintf("%s: bank reports %s %d %s, the rail decided no such settlement", b.Ref, what, b.BankAmount, b.Currency)
	case "missing":
		f.Reason, f.Detail = domain.ReasonStatementMissing, fmt.Sprintf("%s: rail settled %s %d %s, the bank's statement does not show it", b.Ref, what, b.RailAmount, b.Currency)
	default:
		f.Reason, f.Detail = domain.ReasonStatementMismatch, fmt.Sprintf("%s: rail settled %s %d, the bank reports %d %s", b.Ref, what, b.RailAmount, b.BankAmount, b.Currency)
	}
	return f
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ReconcileJob runs Reconcile; wrap it in a scheduler.Loop.
func (s *Service) ReconcileJob(pageSize int) func(context.Context) {
	return s.once("reconcile", func(ctx context.Context, now time.Time) error {
		_, err := s.Reconcile(ctx, now, pageSize)
		return err
	})
}
