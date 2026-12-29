package rails

import (
	"context"
	"net/http"
	"time"

	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/rails/internal/adapters"
	"github.com/irfanali17899/fintech/rails/internal/persistence"
)

// Module is the payment rails this deployment supports. It serves no routes
// and runs no jobs of its own: the ledger drives it through its ports.
type Module struct {
	registry ports.RailRegistry
}

func New(db *database.DB) *Module {
	attempts := persistence.NewAttemptRepo(db.DB)
	outcomes := persistence.NewOutcomeRepo(db.DB)
	store := adapters.NewStore(db, attempts, outcomes)

	return &Module{registry: adapters.NewRegistry(
		db,
		attempts,
		outcomes,
		adapters.NullRail{},
		adapters.NewRTPRail(store, "raast", "PKR"),
		adapters.NewRTPRail(store, "sarie", "SAR"),
		adapters.NewCardRail(store, 48*time.Hour),
		adapters.NewSwiftRail(store, 72*time.Hour),
	)}
}

// Registry is what the ledger needs from rails.
func (m *Module) Registry() ports.RailRegistry { return m.registry }

func (m *Module) Name() string { return "rails" }

func (m *Module) Migrate(ctx context.Context, db *database.DB, dbURL string) error {
	return Migrate(ctx, db.DB, dbURL)
}

func (m *Module) RegisterRoutes(*http.ServeMux) {}
func (m *Module) Start(context.Context)         {}
func (m *Module) Stop()                         {}
