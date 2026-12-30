package ledger

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/ledger/internal/adapter"
	"github.com/irfanali17899/fintech/ledger/internal/application"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
	transporthttp "github.com/irfanali17899/fintech/ledger/internal/transport/http"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/scheduler"
)

type Module struct {
	db       *database.DB
	svc      *application.Service
	ledger   *adapter.Ledger
	jobs     []*scheduler.Loop
	handlers []interface{ RegisterRoutes(*http.ServeMux) }
	admin    *transporthttp.AdminHandler
}

// Option changes one of the ledger's limits from its default.
type Option func(*application.Policy)

// WithMaxBackdate sets how far before now a transaction's effective date may
// be (default 30 days).
func WithMaxBackdate(d time.Duration) Option {
	return func(p *application.Policy) { p.MaxBackdate = d }
}

// WithKeyTTL sets how long a caller's idempotency key is kept (default 30
// days); a retry after that is treated as a new request.
func WithKeyTTL(d time.Duration) Option {
	return func(p *application.Policy) { p.KeyTTL = d }
}

func New(db *database.DB, rails ports.RailRegistry, opts ...Option) *Module {
	policy := application.DefaultPolicy
	for _, o := range opts {
		o(&policy)
	}
	stores := persistence.NewStores(db)
	svc := application.NewService(persistence.NewUnitOfWork(db, stores), stores, rails, policy)

	ledger := adapter.NewLedger(svc)
	return &Module{
		db:     db,
		svc:    svc,
		ledger: ledger,
		admin:  transporthttp.NewAdminHandler(adapter.NewAdmin(svc)),
		jobs: []*scheduler.Loop{
			scheduler.New("expire-holds", time.Minute, svc.ExpirerJob(500)),
			scheduler.New("rail-outbox", 5*time.Second, svc.RelayJob(50)),
			scheduler.New("outcomes", 10*time.Second, svc.OutcomesJob(20)),
			scheduler.New("checkpoint", 5*time.Minute, svc.CheckpointJob()),
			scheduler.New("reconcile", 15*time.Minute, svc.ReconcileJob(50)),
			scheduler.New("expire-keys", time.Hour, svc.KeysJob(1000)),
		},
		handlers: []interface{ RegisterRoutes(*http.ServeMux) }{
			transporthttp.NewAccountHandler(ledger),
			transporthttp.NewTransactionHandler(ledger),
		},
	}
}

func (m *Module) Name() string { return "ledger" }

func (m *Module) Migrate(ctx context.Context, db *database.DB, dbURL string) error {
	return Migrate(ctx, db.DB, dbURL)
}

// API is the ledger as other modules see it. There is deliberately no
// accessor for the admin surface: it is wired to this module's own transport
// and never handed to another module.
func (m *Module) API() api.Ledger { return m.ledger }

// RegisterAdminRoutes serves rebuild, verify and reconciliation: for the
// private admin listener only.
func (m *Module) RegisterAdminRoutes(mux *http.ServeMux) {
	m.admin.RegisterRoutes(mux)
}

func (m *Module) RegisterRoutes(mux *http.ServeMux) {
	for _, h := range m.handlers {
		h.RegisterRoutes(mux)
	}
}

func (m *Module) Seed(ctx context.Context) error {
	return m.svc.SeedSystem(ctx)
}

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
		slog.Warn("ledger telemetry close", "error", err)
	}
}
