package rails

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/platform/httpx"
	"github.com/irfanali17899/fintech/rails/internal/adapters"
	"github.com/irfanali17899/fintech/rails/internal/domain"
	"github.com/irfanali17899/fintech/rails/internal/persistence"
)

// Module is the payment rails this deployment supports. The ledger drives it
// through its ports; the simulator, on the admin listener, plays the outside
// world that answers.
type Module struct {
	registry  ports.RailRegistry
	simulator *adapters.Simulator
}

func New(db *database.DB) *Module {
	attempts := persistence.NewAttemptRepo(db.DB)
	decisions := persistence.NewDecisionRepo(db.DB)
	statements := persistence.NewStatementRepo(db.DB)
	store := adapters.NewStore(db, attempts, decisions)
	rails := []ports.Rail{
		adapters.NullRail{},
		adapters.NewRTPRail(store, "raast", "PKR"),
		adapters.NewRTPRail(store, "sarie", "SAR"),
		adapters.NewCardRail(store, 48*time.Hour),
		adapters.NewSwiftRail(store, 72*time.Hour),
	}
	canBounce := make(map[string]bool, len(rails))
	for _, r := range rails {
		canBounce[r.Name()] = r.Properties().CanBounce
	}
	return &Module{
		registry:  adapters.NewRegistry(db, attempts, decisions, statements, rails...),
		simulator: adapters.NewSimulator(store, statements, canBounce),
	}
}

// Registry is what the ledger needs from rails.
func (m *Module) Registry() ports.RailRegistry { return m.registry }

// Simulator decides transfers the way a network's webhook would.
func (m *Module) Simulator() Simulator { return m.simulator }

func (m *Module) Name() string { return "rails" }

func (m *Module) Migrate(ctx context.Context, db *database.DB, dbURL string) error {
	return Migrate(ctx, db.DB, dbURL)
}

func (m *Module) RegisterRoutes(*http.ServeMux) {}

// RegisterAdminRoutes serves the simulator: stand-ins for the webhooks a real
// network sends when it settles or bounces a transfer.
func (m *Module) RegisterAdminRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /admin/rails/transactions/{id}/settle", func(w http.ResponseWriter, r *http.Request) {
		id, err := httpx.PathUUID(r, "id")
		if err == nil {
			err = simulatorError(m.simulator.Settle(r.Context(), id))
		}
		httpx.NoContent(w, err)
	})
	mux.HandleFunc("POST /admin/rails/transactions/{id}/bounce", func(w http.ResponseWriter, r *http.Request) {
		id, err := httpx.PathUUID(r, "id")
		var body bounceRequest
		if err == nil {
			body, err = httpx.Decode[bounceRequest](r)
		}
		if err == nil {
			if body.Reason == "" {
				body.Reason = "rejected by the receiving bank"
			}
			err = simulatorError(m.simulator.Bounce(r.Context(), id, body.Reason))
		}
		httpx.NoContent(w, err)
	})
	mux.HandleFunc("POST /admin/rails/{rail}/statements", func(w http.ResponseWriter, r *http.Request) {
		n, err := m.simulator.Statement(r.Context(), r.PathValue("rail"))
		httpx.Created(w, statementResponse{Lines: n}, simulatorError(err))
	})
	mux.HandleFunc("POST /admin/rails/{rail}/statements/lines", func(w http.ResponseWriter, r *http.Request) {
		body, err := httpx.Decode[statementLineRequest](r)
		if err == nil && (body.Ref == "" || body.Amount <= 0 || len(body.Currency) != 3 ||
			(body.Kind != "settle" && body.Kind != "refund") || (body.Kind == "refund") != (body.Key != "")) {
			err = errdefs.Validationf("INVALID_STATEMENT_LINE", "a line needs ref, a positive amount, a currency, and kind settle, or refund with its key")
		}
		if err == nil {
			err = simulatorError(m.simulator.AddStatementLine(r.Context(), StatementLine{
				Rail: r.PathValue("rail"), Ref: body.Ref, Kind: domain.Kind(body.Kind), Key: body.Key,
				Amount: body.Amount, Currency: body.Currency,
			}))
		}
		httpx.NoContent(w, err)
	})
}

type bounceRequest struct {
	Reason string `json:"reason"`
}

type statementResponse struct {
	Lines int64 `json:"lines"`
}

type statementLineRequest struct {
	Ref      string `json:"ref"`
	Kind     string `json:"kind"`
	Key      string `json:"key"`
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

func simulatorError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrAttemptNotFound):
		return errdefs.NotFoundf("ATTEMPT_NOT_FOUND", "no rail attempt for this transaction")
	case errors.Is(err, domain.ErrWrongState):
		return errdefs.Conflictf("ATTEMPT_ALREADY_DECIDED", "the rail has already decided this transfer")
	case errors.Is(err, domain.ErrCannotBounce):
		return errdefs.Conflictf("RAIL_CANNOT_BOUNCE", "this rail does not bounce transfers")
	case errors.Is(err, domain.ErrUnknownRail):
		return errdefs.NotFoundf("UNKNOWN_RAIL", "no such rail")
	default:
		return err
	}
}

func (m *Module) Start(context.Context) {}
func (m *Module) Stop()                 {}
