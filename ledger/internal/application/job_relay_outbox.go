package application

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/ports"
)

// RelayStats reports one relay run.
type RelayStats struct{ Claimed, Sent, Failed int }

// RelayOutbox sends queued rail commands. Every Rail call is idempotent on
// the transaction id (and refund key), so a crash between the call and
// marking the row sent only means the rail is asked again. A failure backs
// the row off; the rest of the batch goes on.
func (s *Service) RelayOutbox(ctx context.Context, now time.Time, batchSize int) (RelayStats, error) {
	lease := time.Duration(batchSize)*railCallBudget + leaseSlack
	msgs, err := s.stores.RailCommands.ClaimDue(ctx, now, lease, batchSize)
	st := RelayStats{Claimed: len(msgs)}
	if err != nil {
		return st, err
	}
	for _, m := range msgs {
		if err := s.send(ctx, m); err != nil {
			st.Failed++
			slog.WarnContext(ctx, "rail command failed", "command", m.Command, "rail", m.Rail, "transaction_id", m.TransactionID, "error", err)
			if err := s.stores.RailCommands.RecordFailure(ctx, m.ID, err.Error()); err != nil {
				return st, err
			}
			continue
		}
		st.Sent++
		if err := s.stores.RailCommands.MarkSent(ctx, m.ID); err != nil {
			return st, err
		}
	}
	return st, nil
}

func (s *Service) send(ctx context.Context, m domain.RailCommand) error {
	rail, ok := s.rails.Get(m.Rail)
	if !ok {
		return domain.ErrUnknownRail(m.Rail)
	}
	return s.telemetry.railCall(ctx, m.Rail, string(m.Command), func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, railCallBudget)
		defer cancel()
		switch m.Command {
		case domain.CommandInitiate:
			return rail.Initiate(ctx, ports.RailInitiateRequest{
				TransactionID: m.TransactionID, Amount: m.Amount, Currency: m.Currency, Kind: string(m.Kind),
			})
		case domain.CommandCancel:
			// already settled or bounced: that decision reaches the ledger
			// instead, so there is nothing left to send
			if err := rail.Cancel(ctx, m.TransactionID); err != nil && !errors.Is(err, ports.ErrRailAlreadyDecided) {
				return err
			}
			return nil
		case domain.CommandRefund:
			return rail.Reverse(ctx, *m.OriginalID, m.TransactionID.String(), m.Amount)
		}
		return nil
	})
}

// RelayJob drains the outbox in leased batches; wrap it in a scheduler.Loop.
func (s *Service) RelayJob(batchSize int) func(context.Context) {
	return func(ctx context.Context) {
		for ctx.Err() == nil {
			now, err := s.Now(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "relay job failed", "error", err)
				return
			}
			st, err := s.RelayOutbox(ctx, now, batchSize)
			if err != nil {
				slog.ErrorContext(ctx, "relay job failed", "error", err)
				return
			}
			if st.Claimed < batchSize {
				return
			}
		}
	}
}
