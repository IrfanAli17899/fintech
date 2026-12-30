// Package api is the ledger's inbound contract: what other modules and the
// ledger's own transports may call. It is designed as if remote: every
// mutating call takes a required idempotency key, errors are *errdefs.Error
// carrying a code from package codes, and types are plain values.
package api

import (
	"context"

	"github.com/google/uuid"
)

// Ledger is what products use. It has no administrative operations; those are
// on LedgerAdmin, which the module never hands to another module.
type Ledger interface {
	// CreateAccount opens an account. An owner has at most one account per
	// type and currency; a second attempt returns codes.AccountExists.
	CreateAccount(ctx context.Context, cmd CreateAccount) (Account, error)
	GetAccount(ctx context.Context, id uuid.UUID) (Account, error)
	ListAccounts(ctx context.Context, q AccountQuery) ([]Account, error)
	Balance(ctx context.Context, accountID uuid.UUID) (Balance, error)
	// History pages an account's entries newest first, optionally narrowed
	// by kind and by when entries were written.
	History(ctx context.Context, accountID uuid.UUID, q HistoryQuery) (HistoryPage, error)

	// Post records a balanced transaction. On any external rail it comes back
	// pending; the rail is told after commit and settles or bounces it later.
	Post(ctx context.Context, cmd PostTransaction) (Result, error)
	// Reverse refunds all or part of a posted transaction. On a rail-backed
	// transaction the refund comes back pending until the rail confirms it.
	Reverse(ctx context.Context, cmd Reverse) (Result, error)
	// Capture posts all or part of an internal hold; with Final it also
	// releases the rest. Capturing more than is held returns
	// codes.CaptureExceedsHold: charge the difference as a new Post. A hold a
	// rail owns returns codes.RailManagedHold: the rail settles it.
	Capture(ctx context.Context, cmd Capture) (Result, error)
	// Void releases a hold. On a rail-backed hold it queues a cancel and the
	// hold comes back still pending until the rail decides: voided if the
	// cancel won, settled if the rail had already settled it. A rail that
	// cannot cancel returns codes.RailCannotCancel.
	Void(ctx context.Context, cmd Void) (Result, error)
	// Settle posts a pending transaction in place. A hold that already has
	// captures returns codes.HoldPartiallyCaptured: finish it with a final
	// Capture.
	Settle(ctx context.Context, cmd Settle) (Result, error)

	GetTransaction(ctx context.Context, id uuid.UUID) (Transaction, error)
}

type callerKey struct{}

// AsModule marks ctx as a call from the named module. A transaction posted
// with Managed belongs to that module, and only calls marked with the same
// name may change it; any other caller gets codes.TransactionManaged.
//
// In one binary this is trust, not security: any module can claim any name.
// It keeps HTTP callers (whose transport never marks ctx) and mistakes away
// from a module's money; across a network the name comes from the peer's
// verified identity instead.
func AsModule(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, callerKey{}, name)
}

// CallerModule is the name AsModule put on ctx, or "".
func CallerModule(ctx context.Context) string {
	name, _ := ctx.Value(callerKey{}).(string)
	return name
}

// LedgerAdmin is for operators: rebuilding and checking derived state.
type LedgerAdmin interface {
	RebuildBalances(ctx context.Context) error
	VerifyBalances(ctx context.Context) ([]BalanceMismatch, error)
	// Reconcile compares every rail attempt with the ledger and reports
	// disagreements. It never changes either side.
	Reconcile(ctx context.Context) (ReconciliationReport, error)
}
