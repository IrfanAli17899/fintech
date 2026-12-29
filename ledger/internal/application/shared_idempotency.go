package application

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

// replay describes an idempotency key that has already completed.
type replay struct {
	ResourceID uuid.UUID
}

// claimKey attempts to claim key for this request. It returns (nil, nil) when
// the key is new and the caller should proceed, (*replay, nil) when the same
// request was already completed, and an error when the key was reused with a
// different payload. Must be called on a tx-bound repo; the caller links the
// key to its result with SetResource before commit.
func claimKey(ctx context.Context, keys *persistence.IdempotencyRepo, scope domain.KeyScope, key, hash string, rt domain.ResourceType) (*replay, error) {
	if key == "" {
		return nil, domain.ErrIdempotencyKeyRequired()
	}
	if len(key) > domain.MaxIdempotencyKey {
		return nil, domain.ErrIdempotencyKeyTooLong(len(key))
	}
	_, err := keys.Insert(ctx, scope, key, hash, rt)
	if err == nil {
		return nil, nil
	}
	if !errdefs.Is(err, domain.CodeIdempotencyKeyExists) {
		return nil, err
	}

	existing, err := keys.Get(ctx, scope, key)
	if err != nil {
		return nil, err
	}
	if existing.RequestHash != hash {
		return nil, domain.ErrIdempotencyKeyReused(key)
	}
	if existing.ResourceID == nil {
		return nil, errdefs.Internalf(nil, "idempotency key %s committed without resource", key)
	}
	return &replay{ResourceID: *existing.ResourceID}, nil
}

// idempotent runs fn in one transaction under an idempotency key; see claimed.
func (s *Service) idempotent(ctx context.Context, scope domain.KeyScope, key, hash string, fn func(persistence.Stores) (*domain.Transaction, error)) (*domain.Transaction, bool, error) {
	var (
		t        *domain.Transaction
		replayed bool
	)
	err := s.uow.Do(ctx, func(r persistence.Stores) error {
		var err error
		t, replayed, err = s.claimed(ctx, r, scope, key, hash, func() (*domain.Transaction, error) { return fn(r) })
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return t, replayed, nil
}

// claimed is the idempotency protocol inside the caller's transaction: a key
// already used for the same request replays the transaction it produced; a
// new key runs fn and is linked to the transaction fn returns, before commit.
func (s *Service) claimed(ctx context.Context, r persistence.Stores, scope domain.KeyScope, key, hash string, fn func() (*domain.Transaction, error)) (*domain.Transaction, bool, error) {
	rp, err := claimKey(ctx, r.Keys, scope, key, hash, domain.ResourceTransaction)
	if err != nil {
		return nil, false, err
	}
	if rp != nil {
		t, err := s.loadTransaction(ctx, r.Transactions, r.Entries, rp.ResourceID)
		return t, true, err
	}
	t, err := fn()
	if err != nil {
		return nil, false, err
	}
	return t, false, r.Keys.SetResource(ctx, scope, key, t.ID)
}
