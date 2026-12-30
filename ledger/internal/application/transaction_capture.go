package application

import (
	"context"
	"strconv"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
)

// System is set only by the outcome worker; it lets a capture or void act on
// a hold a rail owns. HTTP callers never set it.
type CaptureCommand struct {
	HoldID         uuid.UUID
	Amount         int64 // 0 = full
	Final          bool  // release whatever is left after this capture and close the hold
	IdempotencyKey string
	Caller         string // the calling module; empty for HTTP
	System         bool
}

func (s *Service) Capture(ctx context.Context, cmd CaptureCommand) (*domain.Transaction, bool, error) {
	hash := domain.HashOf("capture", cmd.HoldID.String(), strconv.FormatInt(cmd.Amount, 10), strconv.FormatBool(cmd.Final))
	created, replayed, err := s.idempotent(ctx, domain.SpaceFor(cmd.System, cmd.Caller), cmd.IdempotencyKey, hash, func(r persistence.Stores) (*domain.Transaction, error) {
		h, err := s.lockPending(ctx, r, cmd.HoldID)
		if err != nil {
			return nil, err
		}
		if err := checkManager(h, cmd.Caller, cmd.System); err != nil {
			return nil, err
		}
		// only the outcome worker may capture what a rail owns
		if h.RailBacked() && !cmd.System {
			return nil, domain.ErrRailManagedHold(h.ID, h.Rail)
		}
		capturedBy, err := r.Transactions.ChildAmountsByAccount(ctx, h.ID, domain.RelationCaptures)
		if err != nil {
			return nil, err
		}

		captured := h.Consumed(capturedBy)
		held := h.Total()
		remaining := held - captured
		amount := cmd.Amount
		if amount == 0 {
			amount = remaining
		}
		if amount <= 0 || amount > remaining {
			return nil, domain.ErrCaptureExceedsHold(h.ID, remaining, amount)
		}

		child := domain.Transaction{
			Kind:           h.Kind,
			Relation:       ptr(domain.RelationCaptures),
			Status:         domain.TransactionStatusPosted,
			IdempotencyKey: cmd.IdempotencyKey,
			ParentID:       &h.ID,
			Rail:           h.Rail,
			ManagedBy:      h.ManagedBy,
			Entries:        h.Scaled(amount, capturedBy),
		}
		if err := child.Validate(); err != nil {
			return nil, err
		}

		// release exactly this capture's share of the reservation before posting,
		// so the funds check sees the right available
		if err := s.releaseReservation(ctx, r, pendingSums(child)); err != nil {
			return nil, err
		}
		created, err := s.post(ctx, r, child)
		if err != nil {
			return nil, err
		}
		if cmd.Final || captured+amount == held {
			if err := s.closeHold(ctx, r, h, nil); err != nil {
				return nil, err
			}
		}
		return created, nil
	})
	if err != nil {
		return nil, false, err
	}
	if !replayed {
		s.telemetry.posted(ctx, created)
	}
	return created, replayed, nil
}

// SettleRail posts everything a deferred transaction still holds, once its
// rail has confirmed the funds. Idempotent on the transaction id.
func (s *Service) SettleRail(ctx context.Context, id uuid.UUID) (*domain.Transaction, bool, error) {
	return s.Capture(ctx, CaptureCommand{HoldID: id, IdempotencyKey: "settle:" + id.String(), System: true})
}
