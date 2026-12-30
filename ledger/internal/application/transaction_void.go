package application

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
)

type VoidCommand struct {
	HoldID         uuid.UUID
	IdempotencyKey string
	Reason         string
	Caller         string // the calling module; empty for HTTP
	System         bool
}

// Void releases whatever a hold still reserves and marks it voided. Captures
// already posted against it are untouched.
func (s *Service) Void(ctx context.Context, cmd VoidCommand) (*domain.Transaction, bool, error) {
	var (
		voided   *domain.Transaction
		replayed bool
	)
	err := s.uow.Do(ctx, func(r persistence.Stores) error {
		var err error
		voided, replayed, err = s.voidLocked(ctx, r, cmd)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return voided, replayed, nil
}

// voidLocked is Void's work inside the caller's transaction: claim the key,
// lock the hold, release what it still reserves.
func (s *Service) voidLocked(ctx context.Context, r persistence.Stores, cmd VoidCommand) (*domain.Transaction, bool, error) {
	hash := domain.HashOf("void", cmd.HoldID.String(), cmd.Reason)
	return s.claimed(ctx, r, domain.SpaceFor(cmd.System, cmd.Caller), cmd.IdempotencyKey, hash, func() (*domain.Transaction, error) {
		h, err := s.void(ctx, r, cmd)
		if err != nil {
			return nil, err
		}
		// the locked row carries no summary; add what a read would show, from
		// the same transaction
		raw, err := r.Transactions.Summary(ctx, h.ID)
		if err != nil {
			return nil, err
		}
		h.Summary = domain.Summarize(h.Status, raw)
		return h, nil
	})
}

// void checks a hold can go and releases it.
func (s *Service) void(ctx context.Context, r persistence.Stores, cmd VoidCommand) (*domain.Transaction, error) {
	h, err := s.lockPending(ctx, r, cmd.HoldID)
	if err != nil {
		return nil, err
	}
	if err := checkManager(h, cmd.Caller); err != nil {
		return nil, err
	}

	var reason *string
	if cmd.Reason != "" {
		reason = &cmd.Reason
	}
	if err := s.closeHold(ctx, r, h, reason); err != nil {
		return nil, err
	}
	h.Status = domain.TransactionStatusVoided
	h.StatusReason = reason
	return h, nil
}
