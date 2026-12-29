package adapters

import (
	"context"
	"fmt"
	"strings"

	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// RTPRail simulates an instant, irreversible bank rail such as Raast (PKR) or SARIE (SAR).
type RTPRail struct {
	store    Store
	name     string
	currency string
}

func NewRTPRail(s Store, name, currency string) *RTPRail {
	return &RTPRail{store: s, name: name, currency: currency}
}

func (r *RTPRail) Name() string { return r.name }

func (r *RTPRail) Properties() ports.RailProperties {
	return ports.RailProperties{Instant: true, Reversible: false}
}

func (r *RTPRail) Initiate(ctx context.Context, req ports.RailInitiateRequest) (ports.RailInitiateResult, error) {
	if req.Currency != r.currency {
		return ports.RailInitiateResult{}, fmt.Errorf("%s rail only carries %s, got %s", r.name, r.currency, req.Currency)
	}
	ref := strings.ToUpper(r.name) + "-" + req.TransactionID.String()
	// recorded settled, with no outcome to apply: the ledger posts it now, and
	// reconciliation can still match it
	err := r.store.record(ctx, domain.Attempt{
		Ref: ref, Rail: r.name, TransactionID: req.TransactionID,
		Amount: req.Amount, Currency: req.Currency, State: domain.AttemptSettled,
	})
	if err != nil {
		return ports.RailInitiateResult{}, err
	}
	return ports.RailInitiateResult{Ref: ref, Settlement: ports.SettlementImmediate}, nil
}

func (r *RTPRail) Settle(context.Context, string) error { return nil }
func (r *RTPRail) Cancel(context.Context, string) error { return domain.ErrCannotCancel }
func (r *RTPRail) Reverse(context.Context, string, string, int64) error {
	return domain.ErrNotReversible
}
