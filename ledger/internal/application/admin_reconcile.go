package application

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
	"go.opentelemetry.io/otel/attribute"
)

// Reconcile checks the ledger's own books: the trial balance and the balance
// cache. Money that crossed a rail is reconciled by the module that sent it,
// against the ledger's api. It reports; it never changes anything.
func (s *Service) Reconcile(ctx context.Context, at time.Time) (*domain.ReconciliationReport, error) {
	ctx, span := tracer().Start(ctx, "reconcile")
	defer span.End()
	rep := &domain.ReconciliationReport{At: at}

	// one snapshot, so a write landing between the two reads cannot make a
	// healthy ledger look unbalanced or drifted
	var drift []domain.BalanceMismatch
	err := s.uow.Snapshot(ctx, func(r persistence.Stores) error {
		var err error
		if rep.TrialBalance, err = r.Balances.TrialBalance(ctx); err != nil {
			return err
		}
		// the checkpoint narrows the check to a few accounts; the entries
		// decide, so a stale checkpoint never reports drift on its own
		candidates, err := r.Balances.DriftCandidates(ctx)
		if err != nil || len(candidates) == 0 {
			return err
		}
		drift, err = r.Balances.Verify(ctx, candidates)
		if err == nil && len(drift) < len(candidates) {
			slog.WarnContext(ctx, "balance checkpoint is stale for some accounts; rebuild balances to reset it",
				"accounts", len(candidates)-len(drift))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	for currency, t := range domain.UnbalancedCurrencies(rep.TrialBalance) {
		rep.Add(domain.Finding{Kind: domain.FindingTrialBalance, Detail: fmt.Sprintf(
			"%s: posted debits %d credits %d; pending debits %d credits %d",
			currency, t.Debits, t.Credits, t.PendingDebits, t.PendingCredits)})
	}

	for _, m := range drift {
		rep.Add(domain.Finding{Kind: domain.FindingBalanceDrift,
			Detail: fmt.Sprintf("account %s cached %+v live %+v", m.AccountID, m.Cached, m.Live)})
	}
	span.SetAttributes(attribute.Int("findings", len(rep.Findings)))
	s.telemetry.reconciled(ctx, rep)
	return rep, nil
}
