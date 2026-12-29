package application

import (
	"context"
	"log/slog"
)

// ExpireKeys deletes callers' idempotency keys older than the policy's KeyTTL,
// at most batchSize. The ledger's own keys are kept.
func (s *Service) ExpireKeys(ctx context.Context, batchSize int) (int64, error) {
	return s.stores.Keys.DeleteExpired(ctx, s.policy.KeyTTL, batchSize)
}

// KeysJob drains expired keys in batches; wrap it in a scheduler.Loop.
func (s *Service) KeysJob(batchSize int) func(context.Context) {
	return func(ctx context.Context) {
		var total int64
		for ctx.Err() == nil {
			n, err := s.ExpireKeys(ctx, batchSize)
			if err != nil {
				slog.ErrorContext(ctx, "expire keys job failed", "error", err)
				return
			}
			total += n
			if n < int64(batchSize) {
				break
			}
		}
		if total > 0 {
			slog.InfoContext(ctx, "expired idempotency keys", "count", total)
		}
	}
}
