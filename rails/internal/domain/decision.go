package domain

import (
	"time"

	"github.com/google/uuid"
)

// Kind is what a decision is about: the attempt's fate (settle or cancel) or
// one refund.
type Kind string

const (
	KindSettle Kind = "settle"
	KindCancel Kind = "cancel"
	KindRefund Kind = "refund"
)

// Verdict is what the rail decided.
type Verdict string

const (
	VerdictSettled   Verdict = "settled"
	VerdictBounced   Verdict = "bounced"
	VerdictCancelled Verdict = "cancelled"
)

// Decision is one thing a rail decided about an attempt. Recorded once, never
// changed.
type Decision struct {
	Ref       string
	Kind      Kind
	Key       string // the refund's key; "" for settle and cancel
	Amount    int64
	Verdict   Verdict
	Reason    *string
	CreatedAt time.Time
}

// Delivery is a decision on its way to the ledger, with its attempt's
// correlation and the work state of handing it over.
type Delivery struct {
	Decision
	Rail          string
	TransactionID uuid.UUID
	Delivered     bool // the decision needs ledger action at all
	AppliedAt     *time.Time
	AttemptCount  int
	LastError     *string
	UpdatedAt     time.Time
}

// StatementLine is one movement the bank reports on a rail's settlement account.
type StatementLine struct {
	Rail     string
	Ref      string
	Kind     Kind
	Key      string
	Amount   int64
	Currency string
}

// StatementBreak is a statement line and a decision that do not agree.
type StatementBreak struct {
	Reason        string // unmatched, amount_mismatch, missing
	Rail          string
	Ref           string
	Kind          Kind
	Key           string
	TransactionID *uuid.UUID // the attempt's, when there is one
	RailAmount    int64      // 0 when unmatched
	BankAmount    int64      // 0 when missing
	Currency      string
}
