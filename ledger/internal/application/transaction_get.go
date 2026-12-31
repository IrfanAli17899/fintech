package application

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
)

func (s *Service) GetTransaction(ctx context.Context, id uuid.UUID) (*domain.Transaction, error) {
	return s.loadTransaction(ctx, s.stores.Transactions, s.stores.Entries, id)
}

// Children returns the transactions that capture or reverse the given one.
func (s *Service) Children(ctx context.Context, parentID uuid.UUID) ([]domain.Transaction, error) {
	return s.stores.Transactions.ListByParent(ctx, parentID)
}

const managedMaxLimit = 500

// Managed pages the transactions a module manages, for its reconciliation;
// more says a further page exists.
func (s *Service) Managed(ctx context.Context, managedBy string, after uuid.UUID, limit int) (page []domain.TransactionState, more bool, err error) {
	if managedBy == "" {
		return nil, false, domain.ErrCallerRequired()
	}
	if limit <= 0 || limit > managedMaxLimit {
		limit = managedMaxLimit
	}
	page, err = s.stores.Transactions.Managed(ctx, managedBy, after, limit+1)
	if err != nil || len(page) <= limit {
		return page, false, err
	}
	return page[:limit], true, nil
}
