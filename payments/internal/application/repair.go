package application

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/internal/domain"
)

const (
	// repairAfter leaves the request that created an intent time to place it
	// itself before the repair job steps in.
	repairAfter = 30 * time.Second
	// cancelGrace is added to a rail's settlement delay before payments gives
	// up waiting and asks the rail to withdraw the transfer, so a slow
	// provider is not cancelled early.
	cancelGrace = 48 * time.Hour
)

// RepairStats reports one repair run.
type RepairStats struct{ Checked, Placed, Failed int }

// Repair finishes intents a crash or a failed ledger call left without their
// ledger side. Placing is keyed by the intent, so a repair racing the
// original request finds the same ledger transaction and the same command.
// One that keeps failing is logged and passed over, never blocks the rest.
func (s *Service) Repair(ctx context.Context, now time.Time, pageSize int) (RepairStats, error) {
	var st RepairStats
	err := s.pages(ctx, pageSize, func(after uuid.UUID) ([]*domain.Intent, error) {
		return s.intents.Requested(ctx, now.Add(-repairAfter), after, pageSize)
	}, func(i *domain.Intent) error {
		st.Checked++
		if _, err := s.finishPlacing(ctx, i); err != nil {
			st.Failed++
			slog.WarnContext(ctx, "could not repair payment", "payment_id", i.ID, "error", err)
			return nil
		}
		st.Placed++
		return nil
	})
	return st, err
}

// ExpireStats reports one expiry run.
type ExpireStats struct{ Checked, Cancelled int }

// Expire asks the rail to withdraw payments it has left undecided past its
// settlement delay plus cancelGrace. Payments never voids a hold on its own:
// the rail may still settle it, and money it moved must be on the books. A
// rail that cannot cancel leaves the payment for reconciliation to report.
func (s *Service) Expire(ctx context.Context, now time.Time, pageSize int) (ExpireStats, error) {
	var st ExpireStats
	err := s.pages(ctx, pageSize, func(after uuid.UUID) ([]*domain.Intent, error) {
		return s.intents.Waiting(ctx, now.Add(-cancelGrace), after, pageSize)
	}, func(i *domain.Intent) error {
		st.Checked++
		rail, ok := s.rails.Get(i.Rail)
		if !ok || !rail.Properties().CanCancel || now.Before(i.CreatedAt.Add(rail.Properties().SettlementDelay+cancelGrace)) {
			return nil
		}
		if err := s.intents.RequestCancel(ctx, i); err != nil {
			return err
		}
		slog.InfoContext(ctx, "payment expired: cancel requested", "payment_id", i.ID, "rail", i.Rail)
		st.Cancelled++
		return nil
	})
	return st, err
}

// pages walks every intent a query returns, a page at a time by id.
func (s *Service) pages(ctx context.Context, pageSize int, page func(after uuid.UUID) ([]*domain.Intent, error), each func(*domain.Intent) error) error {
	var after uuid.UUID
	for ctx.Err() == nil {
		got, err := page(after)
		if err != nil {
			return err
		}
		for _, i := range got {
			if err := each(i); err != nil {
				return err
			}
			after = i.ID
		}
		if len(got) < pageSize {
			return nil
		}
	}
	return ctx.Err()
}

// RepairJob runs Repair; wrap it in a scheduler.Loop.
func (s *Service) RepairJob(pageSize int) func(context.Context) {
	return s.once("repair", func(ctx context.Context, now time.Time) error {
		_, err := s.Repair(ctx, now, pageSize)
		return err
	})
}

// ExpireJob runs Expire; wrap it in a scheduler.Loop.
func (s *Service) ExpireJob(pageSize int) func(context.Context) {
	return s.once("expire", func(ctx context.Context, now time.Time) error {
		_, err := s.Expire(ctx, now, pageSize)
		return err
	})
}

func (s *Service) once(name string, run func(context.Context, time.Time) error) func(context.Context) {
	return func(ctx context.Context) {
		now, err := s.Now(ctx)
		if err == nil {
			err = run(ctx, now)
		}
		if err != nil {
			slog.ErrorContext(ctx, name+" job failed", "error", err)
		}
	}
}
