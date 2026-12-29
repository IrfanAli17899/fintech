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
}

func NewService(uow port.UnitOfWork, stores persistence.Stores, rails ports.RailRegistry) *Service {
	return &Service{uow: uow, stores: stores, rails: rails, telemetry: newTelemetry(rails)}
}

// Now is the database's clock: the "now" every job and stored time uses.
func (s *Service) Now(ctx context.Context) (time.Time, error) { return s.stores.Transactions.Now(ctx) }
