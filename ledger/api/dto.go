package api

import (
	"time"

	"github.com/google/uuid"
)

const (
	StatusPending = "pending"
	StatusPosted  = "posted"
	StatusVoided  = "voided"

	DirectionDebit  = "debit"
	DirectionCredit = "credit"
)

type Account struct {
	ID        uuid.UUID
	OwnerType string
	OwnerID   string
	Currency  string
	Type      string
	CreatedAt time.Time
}

type CreateAccount struct {
	OwnerType string
	OwnerID   string
	Currency  string
	Type      string
}

type AccountQuery struct {
	OwnerType string
	OwnerID   string
}

// Balance is in minor units, signed by the account's normal balance.
// Available is what a debit may draw on now: posted minus outgoing holds.
type Balance struct {
	AccountID  uuid.UUID
	Currency   string
	Posted     int64
	PendingIn  int64
	PendingOut int64
	Available  int64
	AsOf       time.Time
}

type EntryInput struct {
	AccountID uuid.UUID
	Amount    int64 // minor units, positive
	Direction string
}

type PostTransaction struct {
	IdempotencyKey string
	Kind           string // the product's own word: topup, pharmacy_sale ...
	Status         string // "" or StatusPosted posts now; StatusPending places a hold
	// Managed hands the transaction's lifecycle to the calling module (see
	// AsModule): only it may capture, void, settle or reverse it afterwards.
	Managed   bool
	ExpiresAt *time.Time
	Entries   []EntryInput
	// Description (up to 500 characters) and Metadata (up to 20 string tags)
	// are kept for display and reporting; the ledger never reads them. Both
	// are part of the request, so reusing a key with different ones is refused.
	Description string
	Metadata    map[string]string
	// EffectiveAt is the business date (default: when it is recorded). It may
	// not be in the future, nor further back than the deployment's backdating
	// limit (default 30 days).
	EffectiveAt *time.Time
}

type Reverse struct {
	IdempotencyKey string
	TransactionID  uuid.UUID
	Kind           string
	Amount         int64 // 0 = whatever is left to reverse
	// Pending reserves the refund and leaves it for the caller to Settle or
	// Void once the rail decides. Managed transactions only.
	Pending bool
}

type Capture struct {
	IdempotencyKey string
	HoldID         uuid.UUID
	Amount         int64 // 0 = everything still held
	// Final releases whatever is still held after this capture and closes the
	// hold. Without it the rest stays reserved for later captures, a Void, or
	// expiry.
	Final bool
}

type Void struct {
	IdempotencyKey string
	HoldID         uuid.UUID
	Reason         string
}

type Settle struct {
	IdempotencyKey string
	TransactionID  uuid.UUID
}

// Result is a write's outcome. Replayed is true when the idempotency key had
// already been used for the same request and the original result is returned.
type Result struct {
	Transaction Transaction
	Replayed    bool
}

type Transaction struct {
	ID           uuid.UUID
	Kind         string
	Relation     string     // "", "captures" or "reverses"
	ParentID     *uuid.UUID // set when Relation is
	Status       string
	StatusReason string
	ManagedBy    string // the module that runs its lifecycle; "" = any caller
	ExpiresAt    *time.Time
	CreatedAt    time.Time
	PostedAt     *time.Time
	Description  string
	Metadata     map[string]string
	EffectiveAt  time.Time
	Entries      []Entry
	Summary      Summary
}

type Entry struct {
	ID        uuid.UUID
	AccountID uuid.UUID
	Amount    int64
	Direction string
	CreatedAt time.Time
}

// Summary is derived from a transaction's children. Settlement is the status,
// except a voided hold whose captures cover it reads "settled_via_children"
// (or "partially_settled" when they cover part of it).
type Summary struct {
	Total      int64
	Captured   int64
	Reversed   int64
	Remaining  int64
	Settlement string
}

// HistoryQuery pages a statement newest first and optionally narrows it.
type HistoryQuery struct {
	Before int64      // an entry seq; 0 = newest
	Limit  int        // 0 = default
	Kind   string     // only this transaction kind; "" = all
	From   *time.Time // effective at or after
	To     *time.Time // effective before
}

type HistoryPage struct {
	Entries    []AccountEntry
	NextBefore int64 // 0 when there is no further page
}

// AccountEntry is one line of a statement. CreatedAt is when the entry was
// written (authorization, for a hold); PostedAt is when it settled.
type AccountEntry struct {
	Seq           int64
	Amount        int64
	Direction     string
	CreatedAt     time.Time
	PostedAt      *time.Time
	EffectiveAt   time.Time
	TransactionID uuid.UUID
	Kind          string
	Description   string
	Status        string
	ParentID      *uuid.UUID
}

// ---- admin ----

type Sums struct {
	Debits         int64
	Credits        int64
	PendingDebits  int64
	PendingCredits int64
}

type BalanceMismatch struct {
	AccountID uuid.UUID
	Cached    Sums
	Live      Sums
}

type ReconciliationReport struct {
	At           time.Time
	Findings     []Finding
	TrialBalance []TrialBalanceLine
}

// TrialBalanceLine sums every entry for one currency and account type. Within
// a currency, debits equal credits; a currency that does not is a finding.
type TrialBalanceLine struct {
	Currency    string
	AccountType string
	Sums        Sums
}

type Finding struct {
	Kind   string // trial_balance, balance_drift
	Detail string
}

// TransactionQuery pages a module's managed transactions after an id.
type TransactionQuery struct {
	ManagedBy string
	After     uuid.UUID // uuid.Nil for the first page
	Limit     int       // 0 or above 500 = 500
}

type TransactionPage struct {
	Transactions []TransactionState
	More         bool // another page follows: ask again after the last id
}

// TransactionState is a transaction's money and where it stands, without its
// entries.
type TransactionState struct {
	ID        uuid.UUID
	Relation  string     // "", "captures" or "reverses"
	ParentID  *uuid.UUID // set when Relation is
	Status    string
	Total     int64
	Currency  string
	CreatedAt time.Time
}
