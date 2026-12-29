package application

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
	"go.opentelemetry.io/otel/attribute"
)

// ExpireHolds voids internal pending transactions past their expiry, at most
// batchSize, one transaction per hold: the row is selected FOR UPDATE SKIP
// LOCKED and voided in the same transaction, so replicas partition the work
// and no transaction ever holds balance locks for more than one hold.
// Rail-backed holds are never expired here; their rail resolves them.
//
// A hold that fails to expire is recorded and retried later with backoff,
// and the batch moves on: one bad hold must not stop every other expiry.
func (s *Service) ExpireHolds(ctx context.Context, now time.Time, batchSize int) (voided int, err error) {
	ctx, span := tracer().Start(ctx, "holds.expire")
	defer func() {
		span.SetAttributes(attribute.Int("voided", voided))
		s.telemetry.expired(ctx, voided)
		span.End()
	}()
	for attempted := 0; attempted < batchSize; attempted++ {
		if err := ctx.Err(); err != nil {
			return voided, err
		}
		var id uuid.UUID
		err := s.uow.Do(ctx, func(r persistence.Stores) error {
			next, ok, err := r.Transactions.NextExpiredHold(ctx, now)
			if err != nil || !ok {
				return err
			}
			id = next
			if _, _, err := s.voidLocked(ctx, r, VoidCommand{HoldID: id, IdempotencyKey: "expire:" + id.String(), Reason: "expired", System: true}); err != nil {
				return err
			}
			return r.Transactions.ClearExpiryFailure(ctx, id)
		})
		switch {
		case err == nil && id == uuid.Nil:
			return voided, nil
		case err == nil:
			voided++
		case id == uuid.Nil || ctx.Err() != nil:
			return voided, err
		default:
			attempts, rerr := s.stores.Transactions.RecordExpiryFailure(ctx, id, err.Error())
			if rerr != nil {
				return voided, rerr
			}
			slog.WarnContext(ctx, "hold expiry failed; will retry", "transaction_id", id, "attempts", attempts, "error", err)
		}
	}
	return voided, nil
}

// ExpirerJob drains due holds; wrap it in a scheduler.Loop.
func (s *Service) ExpirerJob(batchSize int) func(context.Context) {
	return func(ctx context.Context) {
		for ctx.Err() == nil {
			now, err := s.Now(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "expire holds job failed", "error", err)
				return
			}
			n, err := s.ExpireHolds(ctx, now, batchSize)
			if err != nil {
				slog.ErrorContext(ctx, "expire holds job failed", "error", err)
				return
			}
			if n < batchSize {
				return
			}
		}
	}
}
