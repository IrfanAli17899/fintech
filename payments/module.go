// Package payments moves money across rails. It sits above the ledger and
// reaches it only through ledger/api; the ledger never knows a rail.
package payments

import (
	"context"
	"net/http"

	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/payments/api"
	"github.com/irfanali17899/fintech/payments/internal/adapter"
	"github.com/irfanali17899/fintech/payments/internal/application"
	"github.com/irfanali17899/fintech/payments/internal/persistence"
	"github.com/irfanali17899/fintech/platform/database"
)

type Module struct {
	payments *adapter.Payments
}

func New(db *database.DB, ledger ledgerapi.Ledger) *Module {
	svc := application.NewService(persistence.NewIntentRepo(db), ledger)
	return &Module{payments: adapter.NewPayments(svc)}
}

// API is payments as other modules see it.
func (m *Module) API() api.Payments { return m.payments }

func (m *Module) Name() string { return "payments" }

func (m *Module) Migrate(ctx context.Context, db *database.DB, dbURL string) error {
	return Migrate(ctx, db.DB, dbURL)
}

func (m *Module) RegisterRoutes(*http.ServeMux) {}
func (m *Module) Start(context.Context)         {}
func (m *Module) Stop()                         {}
