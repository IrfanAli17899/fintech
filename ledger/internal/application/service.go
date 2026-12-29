package application

import (
	"context"
	"time"

	"github.com/irfanali17899/fintech/ledger/internal/application/port"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
	"github.com/irfanali17899/fintech/ledger/ports"
)

// Service is the ledger's application layer: every use case is a method on it,
// one file per use case. It only holds dependencies; what callers may reach is
// decided by the api interfaces in front of it, not by splitting this type.
type Service struct {
	uow       port.UnitOfWork
	stores    persistence.Stores // pool-bound, for reads outside a unit of work
	rails     ports.RailRegistry
	telemetry *telemetry
	policy    Policy
}

// Policy is the ledger's deployment-chosen limits.
type Policy struct {
	// MaxBackdate is how far before now a transaction's effective date may be.
	MaxBackdate time.Duration
	// KeyTTL is how long a caller's idempotency key is kept; a retry after
	// that is a new request.
	KeyTTL time.Duration
}

// DefaultPolicy is used when a deployment sets no limits.
var DefaultPolicy = Policy{MaxBackdate: 30 * 24 * time.Hour, KeyTTL: 30 * 24 * time.Hour}

func NewService(uow port.UnitOfWork, stores persistence.Stores, rails ports.RailRegistry, policy Policy) *Service {
	return &Service{uow: uow, stores: stores, rails: rails, telemetry: newTelemetry(rails), policy: policy}
}

// Now is the database's clock: the "now" every job and stored time uses.
func (s *Service) Now(ctx context.Context) (time.Time, error) { return s.stores.Transactions.Now(ctx) }

// Close releases what the service registered globally: the backlog gauges'
// callback, which would otherwise keep polling a closed database.
func (s *Service) Close() error {
	return s.telemetry.unregister()
}
