package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	// railCallBudget bounds every call the ledger makes to a rail.
	railCallBudget = 10 * time.Second
	// leaseSlack covers the ledger-side apply and ack after each rail call.
	leaseSlack = 30 * time.Second
)

// OutcomeStats reports one worker run. Claimed is how many rows were leased;
// the rest count what happened to them.
type OutcomeStats struct {
	Claimed                                 int
	Settled, Bounced, Cancelled, Superseded int
	Refunded, Refused, Failed, Diverged     int
}

// Applied is how many claimed outcomes were acted on and acked.
func (s OutcomeStats) Applied() int {
	return s.Settled + s.Bounced + s.Cancelled + s.Superseded + s.Refunded + s.Refused + s.Diverged
}

// What happened to one outcome. Exactly one per outcome: a settle that finds
// its transaction no longer pending is a divergence, not a settle as well.
const (
	resultSettled    = "settled"
	resultBounced    = "bounced"
	resultCancelled  = "cancelled"
	resultSuperseded = "superseded"
	resultRefunded   = "refunded"
	resultRefused    = "refused"
	resultDiverged   = "diverged"
	resultFailed     = "failed"
)

func (s *OutcomeStats) add(result string) {
	switch result {
	case resultSettled:
		s.Settled++
	case resultBounced:
		s.Bounced++
	case resultCancelled:
		s.Cancelled++
	case resultSuperseded:
		s.Superseded++
	case resultRefunded:
		s.Refunded++
	case resultRefused:
		s.Refused++
	case resultDiverged:
		s.Diverged++
	case resultFailed:
		s.Failed++
	}
}

// ApplyOutcomes drives every rail outcome through two idempotent phases: the
// rail decides (settle → outcome row), then the ledger applies the decision
// and acks it. A crash between phases is finished by the next run. The lease
// covers the whole batch, so no other worker can claim a row while this run
// may still reach it.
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

// handleOutcome takes one claimed outcome through both phases and acks it,
// or records a failure so it backs off. Only an error the caller must stop
// for (the rails store itself failing) is returned.
func (s *Service) handleOutcome(ctx context.Context, o ports.Outcome) (result string, err error) {
	ctx, span := tracer().Start(ctx, "outcome.apply", trace.WithAttributes(
		attribute.String("rail", o.Rail), attribute.String("outcome.kind", string(o.Kind))))
	defer func() {
		span.SetAttributes(attribute.String("result", result), attribute.String("decision", string(o.Decision)))
		s.telemetry.outcome(ctx, o, result)
		span.End()
	}()

	if o.Decision == ports.DecisionUndecided {
		d, reason, err := s.askRail(ctx, o)
		if err != nil {
			slog.WarnContext(ctx, "rail could not decide outcome", "rail", o.Rail, "ref", o.Ref, "kind", o.Kind, "error", err)
			return resultFailed, s.rails.RecordFailure(ctx, o, err)
		}
		o.Decision, o.Reason = d, reason
	}

	// a row that keeps failing to apply backs off like one that fails to
	// decide, instead of holding the rest of the batch until the lease ends
	result, err = s.applyOutcome(ctx, o)
	if err != nil {
		slog.WarnContext(ctx, "could not apply outcome", "rail", o.Rail, "ref", o.Ref, "kind", o.Kind, "error", err)
		return resultFailed, s.rails.RecordFailure(ctx, o, err)
	}
	return result, s.rails.MarkApplied(ctx, o)
}

// askRail is phase one: only settle outcomes arrive undecided; cancels and
// refunds are decided synchronously by the call that creates them.
func (s *Service) askRail(ctx context.Context, o ports.Outcome) (ports.Decision, string, error) {
	if o.Kind != ports.OutcomeSettle {
		return "", "", fmt.Errorf("undecided %s outcome; only settle outcomes are decided by the worker", o.Kind)
	}
	rail, ok := s.rails.Get(o.Rail)
	if !ok {
		return "", "", fmt.Errorf("unknown rail %q", o.Rail)
	}
	var bounce *ports.RailBounce
	switch err := s.telemetry.railCall(ctx, o.Rail, "settle", func(ctx context.Context) error {
		callCtx, cancel := context.WithTimeout(ctx, railCallBudget)
		defer cancel()
		return rail.Settle(callCtx, o.Ref)
	}); {
	case err == nil:
		return ports.DecisionSettled, "", nil
	case errors.As(err, &bounce):
		return ports.DecisionBounced, bounce.Reason, nil
	default:
		return "", "", err
	}
}

// applyOutcome is phase two: make the ledger agree with the rail's decision.
func (s *Service) applyOutcome(ctx context.Context, o ports.Outcome) (string, error) {
	var (
		err    error
		result string
	)
	switch {
	case o.Kind == ports.OutcomeSettle && o.Decision == ports.DecisionSettled:
		_, _, err = s.Settle(ctx, o.TransactionID)
		result = resultSettled
	case o.Kind == ports.OutcomeSettle && o.Decision == ports.DecisionBounced:
		_, _, err = s.Bounce(ctx, o.TransactionID, o.Reason)
		result = resultBounced
	case o.Kind == ports.OutcomeSettle && o.Decision == ports.DecisionCancelled:
		// superseded by the cancel outcome, which does the void; ack only
		return resultSuperseded, nil
	case o.Kind == ports.OutcomeCancel && o.Decision == ports.DecisionCancelled:
		_, _, err = s.systemVoid(ctx, o.TransactionID, "cancel:"+o.Ref, "cancelled at rail")
		result = resultCancelled
	case o.Kind == ports.OutcomeRefund:
		// the refund's key is the pending refund child's id
		childID, perr := uuid.Parse(o.Key)
		if perr != nil {
			slog.WarnContext(ctx, "divergence", "why", "refund outcome key is not a transaction id", "rail", o.Rail, "ref", o.Ref, "key", o.Key)
			return resultDiverged, nil
		}
		switch o.Decision {
		case ports.DecisionSettled:
			// not refund-settle: 21a settled refunds by Capture under that key,
			// and reusing it with a different request would never succeed
			_, _, err = s.postPending(ctx, childID, "refund-post:"+o.Key)
			result = resultRefunded
		case ports.DecisionBounced:
			_, _, err = s.systemVoid(ctx, childID, "refund-refuse:"+o.Key, "refund refused: "+o.Reason)
			result = resultRefused
		default:
			slog.WarnContext(ctx, "divergence", "why", "unexpected refund decision", "rail", o.Rail, "ref", o.Ref, "key", o.Key, "decision", o.Decision)
			return resultDiverged, nil
		}
	default:
		slog.WarnContext(ctx, "divergence", "why", "unexpected decision", "rail", o.Rail, "ref", o.Ref, "kind", o.Kind, "decision", o.Decision)
		return resultDiverged, nil
	}

	switch {
	case err == nil:
		return result, nil
	case errdefs.Is(err, domain.CodeTransactionNotPending):
		slog.WarnContext(ctx, "divergence", "why", "rail decided but the ledger transaction is not pending",
			"rail", o.Rail, "ref", o.Ref, "kind", o.Kind, "decision", o.Decision, "transaction_id", o.TransactionID)
		return resultDiverged, nil
	case errdefs.Is(err, domain.CodeTransactionNotFound):
		// the rail knows a transfer the ledger never committed: an orphan.
		// The reconciler (21c) reports these as orphan_attempt.
		slog.WarnContext(ctx, "divergence", "why", "orphan attempt: no ledger transaction", "rail", o.Rail, "ref", o.Ref, "transaction_id", o.TransactionID)
		return resultDiverged, nil
	default:
		return "", err
	}
}

// OutcomesJob drains due outcomes in leased batches; wrap it in a scheduler.Loop.
func (s *Service) OutcomesJob(batchSize int) func(context.Context) {
	return func(ctx context.Context) {
		for ctx.Err() == nil {
			now, err := s.Now(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "outcomes job failed", "error", err)
				return
			}
			st, err := s.ApplyOutcomes(ctx, now, batchSize)
			if err != nil {
				slog.ErrorContext(ctx, "outcomes job failed", "error", err)
				return
			}
			if st.Claimed < batchSize {
				return
			}
		}
	}
}
