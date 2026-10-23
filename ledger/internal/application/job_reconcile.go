package application

import (
	"context"
	"log/slog"
	"time"
)

// ReconcileJob runs Reconcile and logs what it found; wrap it in a scheduler.Loop.
func (s *Service) ReconcileJob(maxLogged int) func(context.Context) {
	return func(ctx context.Context) {
		rep, err := s.Reconcile(ctx, time.Now())
		if err != nil {
			slog.ErrorContext(ctx, "reconcile job failed", "error", err)
			return
		}
		level := slog.LevelInfo
		if !rep.Clean() {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "reconciled", "findings", len(rep.Findings), "attempts", rep.AttemptsChecked)
		for i, f := range rep.Findings {
			if i == maxLogged {
				slog.WarnContext(ctx, "more findings not logged", "count", len(rep.Findings)-maxLogged, "see", "GET /admin/reconciliation")
				break
			}
			slog.WarnContext(ctx, "finding", "kind", f.Kind, "reason", f.Reason, "rail", f.Rail, "ref", f.Ref,
				"transaction_id", f.TransactionID, "detail", f.Detail)
		}
	}
}
