package application

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	ledgercodes "github.com/irfanali17899/fintech/ledger/codes"
	"github.com/irfanali17899/fintech/payments/codes"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	// railCallBudget bounds every call payments makes to a rail.
	railCallBudget = 10 * time.Second
	// leaseSlack covers the work after each rail call: the ledger call, the
	// result and the ack.
	leaseSlack = 30 * time.Second
)

// RelayStats reports one relay run.
type RelayStats struct{ Claimed, Sent, Failed int }

// RelayOutbox sends queued rail commands. Every Rail call is idempotent on
// the intent id (and refund key), so a crash between the call and marking
// the row sent only means the rail is asked again. A failure backs the row
// off; the rest of the batch goes on.
func (s *Service) RelayOutbox(ctx context.Context, now time.Time, batchSize int) (RelayStats, error) {
	lease := time.Duration(batchSize)*railCallBudget + leaseSlack
	msgs, err := s.commands.ClaimDue(ctx, now, lease, batchSize)
	st := RelayStats{Claimed: len(msgs)}
	if err != nil {
		return st, err
	}
	for _, m := range msgs {
		if err := s.send(ctx, m); err != nil {
			st.Failed++
			slog.WarnContext(ctx, "rail command failed", "command", m.Command, "rail", m.Rail, "payment_id", m.IntentID, "error", err)
			if err := s.commands.RecordFailure(ctx, m.ID, err.Error()); err != nil {
				return st, err
			}
			continue
		}
		st.Sent++
		if err := s.commands.MarkSent(ctx, m.ID); err != nil {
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
	return s.tel.railCall(ctx, m.Rail, m.Command, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, railCallBudget)
		defer cancel()
		switch m.Command {
		case domain.CommandInitiate:
			return rail.Initiate(ctx, ports.RailInitiateRequest{
				IntentID: m.IntentID, Amount: m.Amount, Currency: m.Currency, Kind: m.Kind,
			})
		case domain.CommandCancel:
			// already settled or bounced: that decision arrives instead, so
			// there is nothing left to send
			if err := rail.Cancel(ctx, m.IntentID); err != nil && !errors.Is(err, ports.ErrRailAlreadyDecided) {
				return err
			}
			return nil
		case domain.CommandRefund:
			return rail.Reverse(ctx, *m.OriginalIntentID, m.IntentID.String(), m.Amount)
		}
		return nil
	})
}

// OutcomeStats reports one outcome run. Claimed is how many were leased; the
// rest count what happened to them.
type OutcomeStats struct {
	Claimed                             int
	Settled, Bounced, Cancelled, Failed int
	Diverged                            int
}

const (
	resultSettled   = "settled"
	resultBounced   = "bounced"
	resultCancelled = "cancelled"
	resultDiverged  = "diverged"
	resultFailed    = "failed"
)

func (st *OutcomeStats) add(result string) {
	switch result {
	case resultSettled:
		st.Settled++
	case resultBounced:
		st.Bounced++
	case resultCancelled:
		st.Cancelled++
	case resultDiverged:
		st.Diverged++
	case resultFailed:
		st.Failed++
	}
}

// ApplyOutcomes applies the rails' decisions and acks each one. Every step is
// keyed by the intent: the ledger call under a fixed key, the result once per
// intent, so a crash anywhere before the ack only means the next run repeats
// it as a replay.
func (s *Service) ApplyOutcomes(ctx context.Context, now time.Time, batchSize int) (OutcomeStats, error) {
	lease := time.Duration(batchSize)*railCallBudget + leaseSlack
	due, err := s.rails.ClaimDue(ctx, now, lease, batchSize)
	st := OutcomeStats{Claimed: len(due)}
	if err != nil {
		return st, err
	}
	ctx, span := tracer().Start(ctx, "outcomes.batch", trace.WithAttributes(attribute.Int("claimed", len(due))))
	defer span.End()
	for _, o := range due {
		result, err := s.handleOutcome(ctx, o)
		st.add(result)
		if err != nil {
			return st, err
		}
	}
	return st, nil
}

// handleOutcome applies one claimed outcome and acks it, or records a failure
// so it backs off. Only an error the caller must stop for (the rails store
// itself failing) is returned.
func (s *Service) handleOutcome(ctx context.Context, o ports.Outcome) (result string, err error) {
	ctx, span := tracer().Start(ctx, "outcome.apply", trace.WithAttributes(
		attribute.String("rail", o.Rail), attribute.String("outcome.kind", string(o.Kind))))
	defer func() {
		span.SetAttributes(attribute.String("result", result), attribute.String("decision", string(o.Decision)))
		s.tel.outcome(ctx, o, result)
		span.End()
	}()
	result, err = s.applyOutcome(ctx, o)
	if err != nil {
		slog.WarnContext(ctx, "could not apply outcome", "rail", o.Rail, "ref", o.Ref, "kind", o.Kind, "error", err)
		return resultFailed, s.rails.RecordFailure(ctx, o, err)
	}
	return result, s.rails.MarkApplied(ctx, o)
}

// applyOutcome makes the ledger and the payment agree with the rail: close
// the hold the way the rail decided, then record how the payment ended.
func (s *Service) applyOutcome(ctx context.Context, o ports.Outcome) (string, error) {
	i, err := s.intents.Get(ctx, o.IntentID)
	if errdefs.Is(err, codes.PaymentNotFound) {
		slog.WarnContext(ctx, "divergence", "why", "orphan attempt: no payment", "rail", o.Rail, "ref", o.Ref, "payment_id", o.IntentID)
		return resultDiverged, nil
	}
	if err != nil {
		return "", err
	}
	if i.LedgerTransactionID == nil {
		slog.WarnContext(ctx, "divergence", "why", "the rail decided a payment with no hold", "rail", o.Rail, "ref", o.Ref, "payment_id", o.IntentID)
		return resultDiverged, nil
	}
	pay, hold := ledgerapi.AsModule(ctx, Module), *i.LedgerTransactionID

	var (
		result string
		status domain.Status
		reason string
	)
	switch {
	case o.Kind == ports.OutcomeSettle && o.Decision == ports.DecisionSettled:
		_, err = s.ledger.Capture(pay, ledgerapi.Capture{IdempotencyKey: settleKey(i.ID), HoldID: hold, Final: true})
		result, status = resultSettled, domain.StatusSettled
	case o.Kind == ports.OutcomeSettle && o.Decision == ports.DecisionBounced:
		reason = "bounced: " + o.Reason
		_, err = s.ledger.Void(pay, ledgerapi.Void{IdempotencyKey: "bounce:" + i.ID.String(), HoldID: hold, Reason: reason})
		result, status = resultBounced, domain.StatusFailed
	case o.Kind == ports.OutcomeCancel && o.Decision == ports.DecisionCancelled:
		reason = "cancelled at rail"
		_, err = s.ledger.Void(pay, ledgerapi.Void{IdempotencyKey: "cancel:" + i.ID.String(), HoldID: hold, Reason: reason})
		result, status = resultCancelled, domain.StatusCancelled
	default:
		slog.WarnContext(ctx, "divergence", "why", "unexpected decision", "rail", o.Rail, "ref", o.Ref, "kind", o.Kind, "decision", o.Decision)
		return resultDiverged, nil
	}
	if errdefs.Is(err, ledgercodes.TransactionNotPending) {
		slog.WarnContext(ctx, "divergence", "why", "rail decided but the hold is closed",
			"rail", o.Rail, "ref", o.Ref, "kind", o.Kind, "decision", o.Decision, "payment_id", i.ID)
		return resultDiverged, nil
	}
	if err != nil {
		return "", err
	}
	return result, s.intents.Finish(ctx, i.ID, status, reason)
}

func settleKey(id uuid.UUID) string { return "settle:" + id.String() }

// RelayJob drains the outbox in leased batches; wrap it in a scheduler.Loop.
func (s *Service) RelayJob(batchSize int) func(context.Context) {
	return s.drain("relay", batchSize, func(ctx context.Context, now time.Time) (int, error) {
		st, err := s.RelayOutbox(ctx, now, batchSize)
		return st.Claimed, err
	})
}

// OutcomesJob applies due outcomes in leased batches; wrap it in a scheduler.Loop.
func (s *Service) OutcomesJob(batchSize int) func(context.Context) {
	return s.drain("outcomes", batchSize, func(ctx context.Context, now time.Time) (int, error) {
		st, err := s.ApplyOutcomes(ctx, now, batchSize)
		return st.Claimed, err
	})
}

// drain runs batches until one comes back short of full.
func (s *Service) drain(name string, batchSize int, batch func(context.Context, time.Time) (int, error)) func(context.Context) {
	return func(ctx context.Context) {
		for ctx.Err() == nil {
			now, err := s.Now(ctx)
			if err != nil {
				slog.ErrorContext(ctx, name+" job failed", "error", err)
				return
			}
			n, err := batch(ctx, now)
			if err != nil {
				slog.ErrorContext(ctx, name+" job failed", "error", err)
				return
			}
			if n < batchSize {
				return
			}
		}
	}
}
