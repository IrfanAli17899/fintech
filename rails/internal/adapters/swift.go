package adapters

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// SwiftRail simulates a correspondent-banking wire: slow, final, and able to
// bounce before settlement.
type SwiftRail struct {
	store Store
	delay time.Duration
}

func NewSwiftRail(s Store, delay time.Duration) *SwiftRail {
	return &SwiftRail{store: s, delay: delay}
}

func (s *SwiftRail) Name() string { return "swift" }

func (s *SwiftRail) Properties() ports.RailProperties {
	return ports.RailProperties{SettlementDelay: s.delay, CanBounce: true}
}

func (s *SwiftRail) Initiate(ctx context.Context, req ports.RailInitiateRequest) error {
	return s.store.initiate(ctx, domain.Attempt{
		Ref: "SWIFT-" + req.TransactionID.String(), Rail: s.Name(), TransactionID: req.TransactionID,
		Amount: req.Amount, Currency: req.Currency,
	}, nil)
}

func (s *SwiftRail) Cancel(context.Context, uuid.UUID) error { return domain.ErrCannotCancel }

func (s *SwiftRail) Reverse(context.Context, uuid.UUID, string, int64) error {
	return domain.ErrNotReversible
}
