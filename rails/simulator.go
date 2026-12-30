package rails

import (
	"context"

	"github.com/google/uuid"
)

// Simulator decides transfers on rails that decide later, as their network
// would by webhook.
type Simulator interface {
	Settle(ctx context.Context, transactionID uuid.UUID) error
	Bounce(ctx context.Context, transactionID uuid.UUID, reason string) error
}
