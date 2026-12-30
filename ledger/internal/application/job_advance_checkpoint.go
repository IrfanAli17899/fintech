package application

import (
	"context"
	"log/slog"
	"time"

	"github.com/irfanali17899/fintech/ledger/internal/persistence"
)

// checkpointLag keeps the watermark behind every transaction still in
// flight: a row is only folded into the checkpoint once it is older than any
// ledger transaction runs.
const checkpointLag = 15 * time.Minute

// AdvanceCheckpoint folds every transaction created before now minus the lag
// into the balance checkpoints. Returns the watermark it moved from and to.
func (s *Service) AdvanceCheckpoint(ctx context.Context, now time.Time) (from, to int64, err error) {
	err = s.uow.Do(ctx, func(r persistence.Stores) error {
		from, to, err = r.Balances.AdvanceCheckpoint(ctx, now.Add(-checkpointLag))
		return err
	})
	return from, to, err
}

// CheckpointJob advances the balance checkpoints; wrap it in a scheduler.Loop.
func (s *Service) CheckpointJob() func(context.Context) {
	return func(ctx context.Context) {
		now, err := s.Now(ctx)
		if err == nil {
			_, _, err = s.AdvanceCheckpoint(ctx, now)
		}
		if err != nil {
			slog.ErrorContext(ctx, "checkpoint job failed", "error", err)
		}
	}
}
