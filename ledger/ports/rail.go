// Package ports holds the ledger's outbound contracts: what it needs from the
// outside world. Implementers (the rails module) import this package; the
// ledger's own internals use it; consumers of the ledger never need it.
package ports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// RailProperties declare how a rail behaves so the ledger can decide
// lifecycle without knowing which rail it is.
type RailProperties struct {
	Instant         bool // decides within seconds of Initiate
	Reversible      bool
	SettlementDelay time.Duration // how long a transfer usually takes to settle
	CanBounce       bool
	CanCancel       bool // a pending transfer can be withdrawn before settlement
}

type RailInitiateRequest struct {
	TransactionID uuid.UUID
	Amount        int64
	Currency      string
	Kind          string
}

// ErrRailAlreadyDecided is returned (wrapped) by Cancel when the rail has
// already settled or bounced the transfer, so it can no longer be withdrawn.
var ErrRailAlreadyDecided = errors.New("rail has already decided this transfer")

// Rail is the port the ledger uses to move money in or out of the outside
// world. Calls are keyed by the ledger's transaction id and must be
// idempotent: Initiate and Cancel on the id, Reverse on (id, key). A call
// only asks; the rail answers later with a decision the ledger learns of
// through RailRegistry.ClaimDue and acks with MarkApplied. A refusal the
// rail can make (a refund above what settled, a currency it does not carry)
// is a bounced decision, not an error: an error means "ask again later". A
// rail never changes the ledger directly.
type Rail interface {
	Name() string
	Properties() RailProperties
	Initiate(ctx context.Context, req RailInitiateRequest) error
	// Cancel withdraws a transfer before settlement. Wraps
	// ErrRailAlreadyDecided when it has settled or bounced.
	Cancel(ctx context.Context, transactionID uuid.UUID) error
	// Reverse sends amount of a settled transfer back. Idempotent on key;
	// several partial reversals may exist for one transfer.
	Reverse(ctx context.Context, transactionID uuid.UUID, key string, amount int64) error
}

// OutcomeKind is what a rail decided about: the transfer itself, a
// cancellation, or one refund.
type OutcomeKind string

const (
	OutcomeSettle OutcomeKind = "settle"
	OutcomeCancel OutcomeKind = "cancel"
	OutcomeRefund OutcomeKind = "refund"
)

// Decision is where an outcome stands. Exactly one holds, so it is one value
// rather than a set of flags that could contradict each other.
type Decision string

const (
	DecisionSettled   Decision = "settled"   // the action went through
	DecisionBounced   Decision = "bounced"   // the rail refused it
	DecisionCancelled Decision = "cancelled" // withdrawn before settlement
)

// Outcome is a rail decision the ledger must act on.
type Outcome struct {
	Rail          string
	Ref           string
	Kind          OutcomeKind
	Key           string
	TransactionID uuid.UUID
	Amount        int64
	Decision      Decision
	Reason        string
}

// AttemptRecord is one attempt and every outcome recorded for it, as the rail
// sees them; reconciliation compares it with the ledger.
type AttemptRecord struct {
	Rail          string
	Ref           string
	TransactionID uuid.UUID
	Amount        int64
	Currency      string
	CreatedAt     time.Time
	Outcomes      []OutcomeRecord
}

type OutcomeRecord struct {
	Kind         OutcomeKind
	Key          string
	Amount       int64
	Decision     Decision
	Applied      bool
	AttemptCount int
	LastError    string
	UpdatedAt    time.Time
}

// RailRegistry resolves rails by name and hands the ledger the outcomes that
// need work.
type RailRegistry interface {
	Get(name string) (Rail, bool)
	// ClaimDue leases outcomes ready for work, at most limit, for the given
	// lease duration. Partitioned across concurrent callers while the lease
	// holds; the caller must finish or give up before it expires.
	ClaimDue(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]Outcome, error)
	// MarkApplied acks that the ledger acted on an outcome and releases its lease.
	MarkApplied(ctx context.Context, o Outcome) error
	// RecordFailure counts a failed attempt to apply an outcome,
	// backs it off and releases its lease so the backoff decides the retry.
	RecordFailure(ctx context.Context, o Outcome, cause error) error
	// Attempts pages through every attempt with its outcomes, ordered by ref,
	// starting after afterRef ("" for the first page). For reconciliation.
	Attempts(ctx context.Context, afterRef string, limit int) ([]AttemptRecord, error)
	// Backlog is what waits for the worker right now, by the database's clock.
	Backlog(ctx context.Context) (Backlog, error)
	// StatementBreaks compares the bank's statements with the rails'
	// settled decisions. Decisions from `before` on are not yet expected on
	// a statement.
	StatementBreaks(ctx context.Context, before time.Time) ([]StatementBreak, error)
}

// StatementBreak is a bank statement line and a rail decision that disagree:
// Reason is unmatched (the bank moved money no decision explains),
// amount_mismatch, or missing (a settlement the bank never reported).
type StatementBreak struct {
	Reason        string
	Rail          string
	Ref           string
	Kind          OutcomeKind
	Key           string
	TransactionID *uuid.UUID
	RailAmount    int64
	BankAmount    int64
	Currency      string
}

// Backlog is the outcome worker's queue: decisions not yet applied, and how
// long the oldest has waited. A growing age is a stalled or overloaded worker.
type Backlog struct {
	Unapplied       int64
	OldestUnapplied time.Duration
}
