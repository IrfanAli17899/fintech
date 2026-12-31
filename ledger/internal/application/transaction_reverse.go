package application

import (
	"context"
	"strconv"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
)

// ReverseCommand asks for a full (Amount == 0) or partial reversal of a posted transaction.
type ReverseCommand struct {
	Kind           string
	OriginalID     uuid.UUID
	Amount         int64
	IdempotencyKey string
	Caller         string // the calling module; empty for HTTP
	// Pending reserves the money now and leaves the refund for its managing
	// module to Settle or Void. Managed transactions only: an unmanaged
	// pending refund would have no one to close it.
	Pending bool
}

// Reverse posts a refund transaction that undoes all or part of the original.
// The original is locked for the duration so concurrent partial reversals
// cannot together exceed its total; a pending refund counts against it until
// it is voided.
func (s *Service) Reverse(ctx context.Context, cmd ReverseCommand) (*domain.Transaction, bool, error) {
	hash := domain.HashOf("reversal", cmd.OriginalID.String(), cmd.Kind, strconv.FormatInt(cmd.Amount, 10), strconv.FormatBool(cmd.Pending))
	created, replayed, err := s.idempotent(ctx, domain.SpaceFor(false, cmd.Caller), cmd.IdempotencyKey, hash, func(r persistence.Stores) (*domain.Transaction, error) {
		original, err := r.Transactions.LockByID(ctx, cmd.OriginalID)
		if err != nil {
			return nil, err
		}
		if original.Status != domain.TransactionStatusPosted {
			return nil, domain.ErrTransactionNotReversible(original.ID, original.Status)
		}
		if err := checkManager(original, cmd.Caller); err != nil {
			return nil, err
		}
		if cmd.Pending && original.ManagedBy == "" {
			return nil, domain.ErrPendingReverseUnmanaged(original.ID)
		}
		original.Entries, err = r.Entries.ListByTransaction(ctx, original.ID)
		if err != nil {
			return nil, err
		}

		reversedBy, err := r.Transactions.ChildAmountsByAccount(ctx, original.ID, domain.RelationReverses)
		if err != nil {
			return nil, err
		}

		reversed := original.Consumed(reversedBy)
		total := original.Total()
		amount := cmd.Amount
		if amount == 0 {
			amount = total - reversed
		}
		if amount <= 0 || amount > total-reversed {
			return nil, domain.ErrReversalExceedsOriginal(original.ID, total-reversed, amount)
		}

		t := domain.Transaction{
			Kind:           domain.TransactionKind(cmd.Kind),
			Relation:       ptr(domain.RelationReverses),
			Status:         domain.TransactionStatusPosted,
			IdempotencyKey: cmd.IdempotencyKey,
			ParentID:       &original.ID,
			ManagedBy:      original.ManagedBy,
			Entries:        original.Reverse(amount, reversedBy),
		}
		if cmd.Pending {
			t.Status = domain.TransactionStatusPending
		}
		if err := t.Validate(); err != nil {
			return nil, err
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

type SettleCommand struct {
	ID             uuid.UUID
	IdempotencyKey string
	Caller         string // the calling module; empty for HTTP
}

// Settle posts a pending transaction in place: its reservation is released
// and its entries count as posted, on the same row, closed by a settles row.
// A hold with captures cannot settle: its captures already posted part of it,
// and settling the rest in place would count that part twice. Finish such a
// hold with a final capture. Idempotent on key, so an outcome re-applied
// after a crash before its ack is a replay.
func (s *Service) Settle(ctx context.Context, cmd SettleCommand) (*domain.Transaction, bool, error) {
	hash := domain.HashOf("post-pending", cmd.ID.String())
	posted, replayed, err := s.idempotent(ctx, domain.SpaceFor(false, cmd.Caller), cmd.IdempotencyKey, hash, func(r persistence.Stores) (*domain.Transaction, error) {
		h, err := s.lockPending(ctx, r, cmd.ID)
		if err != nil {
			return nil, err
		}
		if err := checkManager(h, cmd.Caller); err != nil {
			return nil, err
		}
		capturedBy, err := r.Transactions.ChildAmountsByAccount(ctx, h.ID, domain.RelationCaptures)
		if err != nil {
			return nil, err
		}
		if h.Consumed(capturedBy) > 0 {
			return nil, domain.ErrHoldPartiallyCaptured(h.ID)
		}

		// releaseReservation locks the balance rows; they stay locked for Apply
		if err := s.releaseReservation(ctx, r, pendingSums(*h)); err != nil {
			return nil, err
		}
		at, err := r.Transactions.MarkPosted(ctx, h.ID)
		if err != nil {
			return nil, err
		}
		h.Status, h.PostedAt = domain.TransactionStatusPosted, &at
		for acc, sums := range h.SumsByAccount() {
			if err := r.Balances.Apply(ctx, acc, sums); err != nil {
				return nil, err
			}
		}
		return h, nil
	})
	if err != nil {
		return nil, false, err
	}
	return posted, replayed, nil
}
