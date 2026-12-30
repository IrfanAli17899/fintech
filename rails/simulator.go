package rails

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// Simulator plays the outside world: it decides transfers on rails that
// decide later, as their network would by webhook, and imports the bank's
// statements.
type Simulator interface {
	Settle(ctx context.Context, transactionID uuid.UUID) error
	Bounce(ctx context.Context, transactionID uuid.UUID, reason string) error
	Statement(ctx context.Context, rail string) (int64, error)
	AddStatementLine(ctx context.Context, l StatementLine) error
}

// StatementLine is one movement the bank reports on a rail's settlement account.
type StatementLine = domain.StatementLine
