// Package payments moves money across rails. It sits above the ledger and
// reaches it only through ledger/api; the ledger never knows a rail.
package payments

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/payments/api"
	"github.com/irfanali17899/fintech/payments/internal/adapter"
	"github.com/irfanali17899/fintech/payments/internal/application"
	"github.com/irfanali17899/fintech/payments/internal/persistence"
	transporthttp "github.com/irfanali17899/fintech/payments/internal/transport/http"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/scheduler"
)

type Module struct {
	svc      *application.Service
	payments *adapter.Payments
	routes   *transporthttp.Handler
	admin    *transporthttp.AdminHandler
	jobs     []*scheduler.Loop
}

func New(db *database.DB, ledger ledgerapi.Ledger, rails ports.RailRegistry) *Module {
	svc := application.NewService(persistence.NewIntentRepo(db), persistence.NewRailCommandRepo(db), ledger, rails)
	payments := adapter.NewPayments(svc)
	return &Module{
		svc:      svc,
		payments: payments,
		routes:   transporthttp.NewHandler(payments),
		admin:    transporthttp.NewAdminHandler(adapter.NewAdmin(svc)),
		jobs: []*scheduler.Loop{
			scheduler.New("rail-outbox", 5*time.Second, svc.RelayJob(50)),
			scheduler.New("outcomes", 10*time.Second, svc.OutcomesJob(20)),
			scheduler.New("repair-intents", 30*time.Second, svc.RepairJob(100)),
			scheduler.New("expire-payments", time.Minute, svc.ExpireJob(200)),
			scheduler.New("reconcile-payments", 15*time.Minute, svc.ReconcileJob(500)),
		},
	}
}

// API is payments as other modules see it.
func (m *Module) API() api.Payments { return m.payments }

func (m *Module) Name() string { return "payments" }

func (m *Module) Migrate(ctx context.Context, db *database.DB, dbURL string) error {
	return Migrate(ctx, db.DB, dbURL)
}

func (m *Module) RegisterRoutes(mux *http.ServeMux) { m.routes.RegisterRoutes(mux) }

// RegisterAdminRoutes serves reconciliation: for the private admin listener only.
func (m *Module) RegisterAdminRoutes(mux *http.ServeMux) { m.admin.RegisterRoutes(mux) }

func (m *Module) Start(ctx context.Context) {
	for _, j := range m.jobs {
		j.Start(ctx)
	}
}

func (m *Module) Stop() {
	for _, j := range m.jobs {
		j.Stop()
	}
	if err := m.svc.Close(); err != nil {
		slog.Warn("payments telemetry close", "error", err)
	}
}
