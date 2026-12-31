package domain

import (
	"time"

	"github.com/google/uuid"
)

// FindingKind groups reconciliation findings by what has to happen next.
type FindingKind string

const (
	// payments and the ledger disagree about a payment's hold; Reason says how
	FindingLedger FindingKind = "ledger"
	// the ledger holds a transaction payments manages but has no payment for
	FindingLedgerOrphan FindingKind = "ledger_orphan"
	// the rail knows a transfer payments never recorded
	FindingOrphanAttempt FindingKind = "orphan_attempt"
	// the rail and payments disagree; Reason says how
	FindingRail FindingKind = "rail"
	// the rail decided but payments has not applied it, well past any lease
	FindingUnapplied FindingKind = "unapplied"
	// a command or an outcome keeps failing
	FindingStuck FindingKind = "stuck"
	// still processing long past the rail's settlement delay, and nothing
	// will ask the rail to withdraw it
	FindingOverdue FindingKind = "overdue"
	// the bank's statement and the rail's decisions disagree; Reason says how
	FindingStatement FindingKind = "statement"
)

// FindingKinds is every kind, for metrics that report zero when one is absent.
var FindingKinds = []FindingKind{FindingLedger, FindingLedgerOrphan, FindingOrphanAttempt,
	FindingRail, FindingUnapplied, FindingStuck, FindingOverdue, FindingStatement}

// Reasons for ledger, rail and statement findings.
const (
	ReasonMissing          = "missing"           // payments placed a hold the ledger does not have
	ReasonStatus           = "status_mismatch"   // the two sides say different things happened
	ReasonAmountMismatch   = "amount_mismatch"   // the two sides hold different amounts
	ReasonCurrencyMismatch = "currency_mismatch" // the two sides hold different currencies
	ReasonClosedButLive    = "closed_but_live"   // payments closed it, the rail can still settle it
	ReasonRefundOrphan     = "refund_orphan"     // the rail refunded something payments never asked for

	ReasonStatementUnmatched = "statement_unmatched"       // the bank moved money no decision explains
	ReasonStatementMissing   = "statement_missing"         // a settlement the bank never reported
	ReasonStatementMismatch  = "statement_amount_mismatch" // the bank and the decision differ in amount
)

// Finding is one thing reconciliation could not make agree.
type Finding struct {
	Kind                FindingKind
	Reason              string
	Rail                string
	PaymentID           uuid.UUID // uuid.Nil when payments has no record
	LedgerTransactionID uuid.UUID // uuid.Nil when it is not about a ledger transaction
	Detail              string
}

// ReconciliationReport is one run: payments against the ledger, the rails
// against payments, and the bank against the rails.
type ReconciliationReport struct {
	At              time.Time
	LedgerChecked   int
	AttemptsChecked int
	Findings        []Finding
}

func (r *ReconciliationReport) Add(f Finding) { r.Findings = append(r.Findings, f) }

func (r ReconciliationReport) Clean() bool { return len(r.Findings) == 0 }
