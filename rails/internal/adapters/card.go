package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// CardRail simulates card acquiring: authorization now, settlement later
// (the simulator decides when), auth reversal before settlement, refunds
// after.
type CardRail struct {
	store Store
	delay time.Duration
}

func NewCardRail(s Store, delay time.Duration) *CardRail {
	return &CardRail{store: s, delay: delay}
}

func (c *CardRail) Name() string { return "card" }

func (c *CardRail) Properties() ports.RailProperties {
	return ports.RailProperties{Reversible: true, SettlementDelay: c.delay, CanCancel: true}
}

// Initiate records the authorization; it settles when the network says so.
func (c *CardRail) Initiate(ctx context.Context, req ports.RailInitiateRequest) error {
	return c.store.initiate(ctx, domain.Attempt{
		Ref: "CARD-" + req.TransactionID.String(), Rail: c.Name(), TransactionID: req.TransactionID,
		Amount: req.Amount, Currency: req.Currency,
	}, nil)
}

// Cancel reverses the authorization before it settles. Idempotent once
// cancelled.
func (c *CardRail) Cancel(ctx context.Context, transactionID uuid.UUID) error {
	return c.store.locked(ctx, transactionID, func(a *domain.Attempt, r txRepos) error {
		err := r.decideFate(ctx, a, domain.KindCancel, domain.VerdictCancelled, nil)
		if errors.Is(err, domain.ErrWrongState) {
			return fmt.Errorf("cancel %s (%s): %w", a.Ref, a.State, ports.ErrRailAlreadyDecided)
		}
		return err
	})
}

// Reverse refunds part of a settled payment; idempotent on key. A refund the
// network refuses (nothing settled, or more than what is left) is recorded as
// a bounced refund for the ledger to apply.
func (c *CardRail) Reverse(ctx context.Context, transactionID uuid.UUID, key string, amount int64) error {
	return c.store.locked(ctx, transactionID, func(a *domain.Attempt, r txRepos) error {
		d := domain.Decision{Ref: a.Ref, Kind: domain.KindRefund, Key: key, Amount: amount, Verdict: domain.VerdictSettled}
		prior, err := r.decisions.Refund(ctx, a.Ref, key)
		if err != nil {
			return err
		}
		if prior != nil {
			d.Verdict = prior.Verdict // a retry: Record compares the amount
		} else if a.State != domain.AttemptSettled {
			d.Verdict, d.Reason = domain.VerdictBounced, ptr("payment is "+string(a.State)+", not settled")
		} else {
			refunded, err := r.decisions.RefundedTotal(ctx, a.Ref)
			if err != nil {
				return err
			}
			if refunded+amount > a.Amount {
				d.Verdict, d.Reason = domain.VerdictBounced, ptr(fmt.Sprintf("refund of %d after %d of %d", amount, refunded, a.Amount))
			}
		}
		return r.decisions.Record(ctx, d, true)
	})
}
