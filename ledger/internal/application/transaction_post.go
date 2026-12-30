package application

import (
	"context"

	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
)

// Post records a balanced transaction atomically. The bool is true when the
// idempotency key had already been used and the original transaction is returned.
func (s *Service) Post(ctx context.Context, t domain.Transaction) (*domain.Transaction, bool, error) {
	return s.PostAs(ctx, "", t)
}

// PostAs is Post for a calling module, whose idempotency keys are its own.
func (s *Service) PostAs(ctx context.Context, caller string, t domain.Transaction) (*domain.Transaction, bool, error) {
	if t.Status == "" {
		t.Status = domain.TransactionStatusPosted
	}
	if err := t.Validate(); err != nil {
		return nil, false, err
	}

	created, replayed, err := s.idempotent(ctx, domain.SpaceFor(false, caller), t.IdempotencyKey, t.Hash(), func(r persistence.Stores) (*domain.Transaction, error) {
		if t.EffectiveAt != nil {
			now, err := r.Transactions.Now(ctx)
			if err != nil {
				return nil, err
			}
			if err := domain.CheckEffectiveAt(*t.EffectiveAt, now, s.policy.MaxBackdate); err != nil {
				return nil, err
			}
		}
		return s.post(ctx, r, t)
	})
	if err != nil {
		return nil, false, err
	}
	if !replayed {
		s.telemetry.posted(ctx, created)
	}
	return created, replayed, nil
}
