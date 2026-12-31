// Package api is payments' inbound contract, designed as if remote like the
// ledger's: every create takes an idempotency key, errors carry a code from
// package codes, types are plain values.
package api

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Payments moves money across a rail. The ledger records it; payments places
// the hold, tells the rail, and closes the hold when the rail decides.
type Payments interface {
	// Create records the request and places its hold. It answers once the
	// hold is placed (processing) or the ledger refused it (failed, with the
	// ledger's code as Reason); the rail decides later. Retrying with the same
	// key returns the payment as it stands now and finishes any step a crash
	// left undone.
	Create(ctx context.Context, cmd Create) (Payment, error)
	// Refund sends part or all of a settled payment back across its rail.
	// The refund is a payment of its own (Kind "refund", ParentID set) with
	// the same lifecycle; the ledger keeps all refunds within what was paid.
	Refund(ctx context.Context, cmd Refund) (Payment, error)
	// Cancel asks the rail to withdraw a payment it has not decided yet. It
	// answers with the payment still processing; the rail decides whether it
	// ends cancelled or as the rail had already decided.
	Cancel(ctx context.Context, id uuid.UUID) (Payment, error)
	Get(ctx context.Context, id uuid.UUID) (Payment, error)
}

type Refund struct {
	IdempotencyKey string
	PaymentID      uuid.UUID
	Amount         int64
}

// Create moves Amount from DebitAccount to CreditAccount across Rail. A
// top-up debits the rail's clearing account and credits the customer; a
// payout the other way round. Currency is the accounts'.
type Create struct {
	IdempotencyKey string
	Rail           string
	Kind           string // the product's own word: topup, payout ...
	Amount         int64
	DebitAccount   uuid.UUID
	CreditAccount  uuid.UUID
}

const (
	StatusRequested  = "requested"  // recorded, hold not placed yet
	StatusProcessing = "processing" // held, waiting for the rail
	StatusSettled    = "settled"
	StatusFailed     = "failed"
	StatusCancelled  = "cancelled"
)

type Payment struct {
	ID                  uuid.UUID
	Rail                string
	Kind                string
	Amount              int64
	Currency            string
	DebitAccount        uuid.UUID
	CreditAccount       uuid.UUID
	ParentID            *uuid.UUID // a refund: the payment it sends back
	Status              string
	Reason              string     // why it failed or was cancelled
	LedgerTransactionID *uuid.UUID // the hold, once placed
	CreatedAt           time.Time
	Replayed            bool // the key was used before; this is the payment as it stands now
}
