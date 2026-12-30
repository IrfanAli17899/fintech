package adapters

import (
	"context"
	"database/sql"
	"time"

	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/rails/internal/domain"
	"github.com/irfanali17899/fintech/rails/internal/persistence"
)

type Registry struct {
	rails      map[string]ports.Rail
	attempts   *persistence.AttemptRepo
	decisions  *persistence.DecisionRepo
	statements *persistence.StatementRepo
	tx         database.TxRunner
}

func NewRegistry(tx database.TxRunner, attempts *persistence.AttemptRepo, decisions *persistence.DecisionRepo, statements *persistence.StatementRepo, rails ...ports.Rail) *Registry {
	r := &Registry{tx: tx, attempts: attempts, decisions: decisions, statements: statements, rails: make(map[string]ports.Rail, len(rails))}
	for _, x := range rails {
		r.rails[x.Name()] = x
	}
	return r
}

func (r *Registry) Get(name string) (ports.Rail, bool) {
	x, ok := r.rails[name]
	return x, ok
}

func (r *Registry) ClaimDue(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]ports.Outcome, error) {
	var claimed []domain.Delivery
	err := r.tx.InTx(ctx, func(tx *sql.Tx) error {
		var err error
		claimed, err = r.decisions.WithTx(tx).ClaimDue(ctx, now, lease, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]ports.Outcome, len(claimed))
	for i, d := range claimed {
		out[i] = ports.Outcome{
			Rail:          d.Rail,
			Ref:           d.Ref,
			Kind:          ports.OutcomeKind(d.Kind),
			Key:           d.Key,
			TransactionID: d.TransactionID,
			Amount:        d.Amount,
			Decision:      ports.Decision(d.Verdict),
			Reason:        deref(d.Reason),
		}
	}
	return out, nil
}

func (r *Registry) MarkApplied(ctx context.Context, o ports.Outcome) error {
	return r.decisions.MarkApplied(ctx, o.Ref, domain.Kind(o.Kind), o.Key)
}

func (r *Registry) RecordFailure(ctx context.Context, o ports.Outcome, cause error) error {
	return r.decisions.RecordFailure(ctx, o.Ref, domain.Kind(o.Kind), o.Key, cause.Error())
}

func (r *Registry) Attempts(ctx context.Context, afterRef string, limit int) ([]ports.AttemptRecord, error) {
	page, err := r.attempts.Page(ctx, afterRef, limit)
	if err != nil || len(page) == 0 {
		return nil, err
	}
	refs := make([]string, len(page))
	for i, a := range page {
		refs[i] = a.Ref
	}
	decided, err := r.decisions.ByRefs(ctx, refs)
	if err != nil {
		return nil, err
	}
	byRef := make(map[string][]ports.OutcomeRecord, len(page))
	for _, d := range decided {
		byRef[d.Ref] = append(byRef[d.Ref], ports.OutcomeRecord{
			Kind:         ports.OutcomeKind(d.Kind),
			Key:          d.Key,
			Amount:       d.Amount,
			Decision:     ports.Decision(d.Verdict),
			Applied:      !d.Delivered || d.AppliedAt != nil,
			AttemptCount: d.AttemptCount,
			LastError:    deref(d.LastError),
			UpdatedAt:    d.UpdatedAt,
		})
	}
	out := make([]ports.AttemptRecord, len(page))
	for i, a := range page {
		out[i] = ports.AttemptRecord{
			Rail: a.Rail, Ref: a.Ref, TransactionID: a.TransactionID,
			Amount: a.Amount, Currency: a.Currency, CreatedAt: a.CreatedAt, Outcomes: byRef[a.Ref],
		}
	}
	return out, nil
}

func (r *Registry) Backlog(ctx context.Context) (ports.Backlog, error) {
	unapplied, oldest, err := r.decisions.Backlog(ctx)
	return ports.Backlog{Unapplied: unapplied, OldestUnapplied: time.Duration(oldest * float64(time.Second))}, err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (r *Registry) StatementBreaks(ctx context.Context, before time.Time) ([]ports.StatementBreak, error) {
	breaks, err := r.statements.Breaks(ctx, before)
	if err != nil {
		return nil, err
	}
	out := make([]ports.StatementBreak, len(breaks))
	for i, b := range breaks {
		out[i] = ports.StatementBreak{
			Reason: b.Reason, Rail: b.Rail, Ref: b.Ref, Kind: ports.OutcomeKind(b.Kind), Key: b.Key,
			TransactionID: b.TransactionID, RailAmount: b.RailAmount, BankAmount: b.BankAmount, Currency: b.Currency,
		}
	}
	return out, nil
}
