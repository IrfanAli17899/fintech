package application

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
	"github.com/irfanali17899/fintech/ledger/ports"
)

type VoidCommand struct {
	HoldID         uuid.UUID
	IdempotencyKey string
	Reason         string
	System         bool
}

// Void releases whatever a hold still reserves and marks it voided. Captures
// already posted against it are untouched.
//
// A rail-backed hold is not voided here: the key is committed, then the rail
// is asked to cancel, and the outcome worker voids once it confirms. The hold
// comes back still pending. A replay of a still-pending rail void asks the rail
// again.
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
	if !cmd.System && voided.RailBacked() && voided.Status == domain.TransactionStatusPending {
		if err := s.cancelAtRail(ctx, voided); err != nil {
			return voided, replayed, err
		}
	}
	return voided, replayed, nil
}

// voidLocked is Void's work inside the caller's transaction: claim the key,
// lock the hold, release what it still reserves. For a rail-backed hold it only
// checks the rail can cancel and links the key; nothing changes until the rail
// decides.
func (s *Service) voidLocked(ctx context.Context, r persistence.Stores, cmd VoidCommand) (*domain.Transaction, bool, error) {
	hash := domain.HashOf("void", cmd.HoldID.String(), cmd.Reason)
	return s.claimed(ctx, r, domain.ScopeFor(cmd.System), cmd.IdempotencyKey, hash, func() (*domain.Transaction, error) {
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

// void checks a hold can go and, unless its rail decides, releases it.
func (s *Service) void(ctx context.Context, r persistence.Stores, cmd VoidCommand) (*domain.Transaction, error) {
	h, err := s.lockPending(ctx, r, cmd.HoldID)
	if err != nil {
		return nil, err
	}

	if h.RailBacked() && !cmd.System {
		// checked before the key is linked, so a refusal never spends it.
		// A pending refund child is a rail.Reverse in flight, which no rail
		// can withdraw; it settles or is refused.
		if h.Relation != nil && *h.Relation == domain.RelationReverses {
			return nil, domain.ErrRailCannotCancel(h.ID, h.Rail)
		}
		if rail, ok := s.rails.Get(h.Rail); !ok || !rail.Properties().CanCancel {
			return nil, domain.ErrRailCannotCancel(h.ID, h.Rail)
		}
		return h, nil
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

// cancelAtRail asks the rail to withdraw a pending transfer, outside any lock.
// Cancel is idempotent at the rail, so a replayed void can safely ask again.
func (s *Service) cancelAtRail(ctx context.Context, h *domain.Transaction) error {
	rail, ok := s.rails.Get(h.Rail)
	if !ok {
		return domain.ErrUnknownRail(h.Rail)
	}
	switch err := s.telemetry.railCall(ctx, h.Rail, "cancel", func(ctx context.Context) error {
		callCtx, cancel := context.WithTimeout(ctx, railCallBudget)
		defer cancel()
		return rail.Cancel(callCtx, h.RailRef)
	}); {
	case err == nil:
		return nil
	case errors.Is(err, ports.ErrRailAlreadyDecided):
		return domain.ErrHoldAlreadySettling(h.ID, h.Rail)
	default:
		return domain.ErrRailFailed(h.Rail, "cancel", err)
	}
}

// Bounce voids a deferred transaction whose rail rejected it before settlement.
func (s *Service) Bounce(ctx context.Context, id uuid.UUID, reason string) (*domain.Transaction, bool, error) {
	return s.Void(ctx, VoidCommand{
		HoldID:         id,
		IdempotencyKey: "bounce:" + id.String(),
		Reason:         "bounced: " + reason,
		System:         true,
	})
}

func (s *Service) systemVoid(ctx context.Context, id uuid.UUID, key, reason string) (*domain.Transaction, bool, error) {
	return s.Void(ctx, VoidCommand{HoldID: id, IdempotencyKey: key, Reason: reason, System: true})
}
