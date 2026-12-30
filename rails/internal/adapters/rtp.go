package adapters

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// RTPRail simulates an instant, irreversible bank rail such as Raast (PKR) or
// SARIE (SAR): it decides as it accepts the transfer.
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
	return ports.RailProperties{Instant: true}
}

// Initiate records the transfer and its decision together: settled, or
// bounced when the rail does not carry the currency.
func (r *RTPRail) Initiate(ctx context.Context, req ports.RailInitiateRequest) error {
	a := domain.Attempt{
		Ref: strings.ToUpper(r.name) + "-" + req.TransactionID.String(), Rail: r.name, TransactionID: req.TransactionID,
		Amount: req.Amount, Currency: req.Currency,
	}
	d := domain.Decision{Ref: a.Ref, Kind: domain.KindSettle, Amount: a.Amount, Verdict: domain.VerdictSettled}
	if req.Currency != r.currency {
		d.Verdict, d.Reason = domain.VerdictBounced, ptr(r.name+" only carries "+r.currency)
	}
	return r.store.initiate(ctx, a, &d)
}

func (r *RTPRail) Cancel(context.Context, uuid.UUID) error { return domain.ErrCannotCancel }

func (r *RTPRail) Reverse(context.Context, uuid.UUID, string, int64) error {
	return domain.ErrNotReversible
}
