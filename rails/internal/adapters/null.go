package adapters

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// NullRail is the internal rail: money that never leaves the ledger. The
// ledger never calls it; it exists so "internal" resolves like any rail.
type NullRail struct{}

func (NullRail) Name() string { return "internal" }

func (NullRail) Properties() ports.RailProperties {
	return ports.RailProperties{Instant: true, Reversible: true}
}

func (NullRail) Initiate(context.Context, ports.RailInitiateRequest) error { return nil }
func (NullRail) Cancel(context.Context, uuid.UUID) error                   { return domain.ErrCannotCancel }
func (NullRail) Reverse(context.Context, uuid.UUID, string, int64) error   { return nil }
