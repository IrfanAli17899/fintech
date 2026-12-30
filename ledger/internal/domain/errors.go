package domain

import (
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/codes"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

// codes that stay inside the ledger; every code a caller can receive is in
// ledger/codes
var (
	CodeIdempotencyKeyExists   = "IDEMPOTENCY_KEY_EXISTS"    // internal: never reaches a caller
	CodeIdempotencyKeyNotFound = "IDEMPOTENCY_KEY_NOT_FOUND" // internal: never reaches a caller
)

// --- accounts ---

func ErrAccountExists(a Account) *errdefs.Error {
	return errdefs.Conflictf(codes.AccountExists, "%s %s already has a %s %s account",
		a.OwnerType, a.OwnerID, a.Currency, a.Type)
}
func ErrAccountNotFound(id uuid.UUID) *errdefs.Error {
	return errdefs.NotFoundf(codes.AccountNotFound, "account %s not found", id)
}
func ErrInvalidAccountType(t AccountType) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidAccountType, "account type %q is not valid", t)
}
func ErrInvalidOwnerType(o OwnerType) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidOwnerType, "owner type %q is not valid", o)
}
func ErrInvalidCurrency(c string) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidCurrency, "currency %q is not an ISO 4217 code", c)
}
func ErrOwnerIDRequired() *errdefs.Error {
	return errdefs.Validationf(codes.OwnerIDRequired, "owner id is required")
}

func ErrOwnerIDTooLong(n int) *errdefs.Error {
	return errdefs.Validationf(codes.OwnerIDTooLong, "owner id is at most %d characters, got %d", MaxOwnerID, n)
}

func ErrIdempotencyKeyTooLong(n int) *errdefs.Error {
	return errdefs.Validationf(codes.IdempotencyKeyTooLong, "idempotency key is at most %d characters, got %d", MaxIdempotencyKey, n)
}

// --- transactions ---

func ErrTransactionNotFound(id uuid.UUID) *errdefs.Error {
	return errdefs.NotFoundf(codes.TransactionNotFound, "transaction %s not found", id)
}

func ErrTransactionUnbalanced(debits, credits int64) *errdefs.Error {
	return errdefs.Validationf(codes.TransactionUnbalanced,
		"debits (%d) must equal credits (%d)", debits, credits)
}

func ErrInvalidTransactionKind(k TransactionKind) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidTransactionKind, "transaction kind %q is not valid", k)
}

func ErrIdempotencyKeyRequired() *errdefs.Error {
	return errdefs.Validationf(codes.IdempotencyKeyRequired, "idempotency key is required")
}

func ErrTooFewEntries(n int) *errdefs.Error {
	return errdefs.Validationf(codes.TooFewEntries,
		"transaction needs at least 2 entries, got %d", n)
}

func ErrInvalidEntryDirection(d EntryDirection) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidEntryDirection, "entry direction %q is not valid", d)
}

func ErrInvalidAmount(a int64) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidAmount, "amount must be a positive integer, got %d", a)
}

func ErrAmountTooLarge(a int64) *errdefs.Error {
	return errdefs.Validationf(codes.AmountTooLarge,
		"amount %d exceeds maximum of %d minor units", a, MaxEntryAmount)
}

func ErrCurrencyMismatch(accountID uuid.UUID, got, want string) *errdefs.Error {
	return errdefs.Validationf(codes.CurrencyMismatch,
		"account %s is %s but transaction is %s", accountID, want, got)
}

func ErrDuplicateAccount(id uuid.UUID) *errdefs.Error {
	return errdefs.Validationf(codes.DuplicateAccount,
		"account %s appears in more than one entry; give each account one leg", id)
}

func ErrTooManyEntries(n int) *errdefs.Error {
	return errdefs.Validationf(codes.TooManyEntries, "a transaction has at most %d entries, got %d", MaxEntries, n)
}

func ErrPendingOnInstantRail(rail string) *errdefs.Error {
	return errdefs.Validationf(codes.PendingOnInstantRail,
		"rail %q settles instantly, so a transaction on it cannot be pending", rail)
}

func ErrInsufficientFunds(id uuid.UUID, available, requested int64) *errdefs.Error {
	return errdefs.Validationf(codes.InsufficientFunds,
		"account %s has %d available, %d requested", id, available, requested)
}

func ErrTransactionNotReversible(id uuid.UUID, status TransactionStatus) *errdefs.Error {
	return errdefs.Validationf(codes.TransactionNotReversible,
		"transaction %s is %s; only posted transactions can be reversed", id, status)
}

func ErrReversalExceedsOriginal(id uuid.UUID, remaining, requested int64) *errdefs.Error {
	return errdefs.Validationf(codes.ReversalExceedsOriginal,
		"transaction %s has %d remaining to reverse, %d requested", id, remaining, requested)
}

func ErrInvalidTransactionStatus(s TransactionStatus) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidTransactionStatus,
		"transaction status %q is not valid for posting; use pending or posted", s)
}

func ErrTransactionNotPending(id uuid.UUID, status TransactionStatus) *errdefs.Error {
	return errdefs.Validationf(codes.TransactionNotPending,
		"transaction %s is %s; only pending transactions can be captured or voided", id, status)
}

func ErrCaptureExceedsHold(id uuid.UUID, held, requested int64) *errdefs.Error {
	return errdefs.Validationf(codes.CaptureExceedsHold,
		"hold %s is for %d, capture of %d requested", id, held, requested)
}

func ErrUnknownRail(name string) *errdefs.Error {
	return errdefs.Validationf(codes.UnknownRail, "rail %q is not available", name)
}

func ErrRailNotReversible(id uuid.UUID, rail string) *errdefs.Error {
	return errdefs.Validationf(codes.RailNotReversible,
		"transaction %s was sent via %s, which does not support reversal", id, rail)
}

func ErrRailManagedHold(id uuid.UUID, rail string) *errdefs.Error {
	return errdefs.Validationf(codes.RailManagedHold,
		"transaction %s is held by %s; only the rail can settle or cancel it", id, rail)
}

func ErrTransactionManaged(id uuid.UUID, by string) *errdefs.Error {
	return errdefs.Conflictf(codes.TransactionManaged,
		"transaction %s is managed by %s; change it through %s", id, by, by)
}

func ErrCallerRequired() *errdefs.Error {
	return errdefs.Validationf(codes.CallerRequired,
		"a managed transaction needs a calling module (api.AsModule)")
}

func ErrHoldPartiallyCaptured(id uuid.UUID) *errdefs.Error {
	return errdefs.Conflictf(codes.HoldPartiallyCaptured,
		"transaction %s has captures; finish it with a final capture, not a settle", id)
}

func ErrRailCannotCancel(id uuid.UUID, rail string) *errdefs.Error {
	return errdefs.Validationf(codes.RailCannotCancel,
		"transaction %s is pending on %s, which does not support cancellation; it will settle or bounce", id, rail)
}

func ErrDescriptionTooLong(n int) *errdefs.Error {
	return errdefs.Validationf(codes.DescriptionTooLong, "description is %d characters, at most %d", n, MaxDescription)
}

func ErrInvalidMetadata(why string) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidMetadata, "metadata: %s", why)
}

func ErrInvalidDateRange() *errdefs.Error {
	return errdefs.Validationf(codes.InvalidDateRange, "from must be before to")
}

func ErrEffectiveAtInFuture(t time.Time) *errdefs.Error {
	return errdefs.Validationf(codes.EffectiveAtInFuture, "effective_at %s is in the future", t.Format(time.RFC3339))
}

func ErrEffectiveAtTooOld(t time.Time, max time.Duration) *errdefs.Error {
	return errdefs.Validationf(codes.EffectiveAtTooOld, "effective_at %s is further back than the %s backdating limit", t.Format(time.RFC3339), max)
}

// Internal signal from the repo that the key already exists; the service
// turns this into a replay or an ErrIdempotencyKeyReused. Never reaches clients.
func ErrIdempotencyKeyExists(key string) *errdefs.Error {
	return errdefs.Conflictf(CodeIdempotencyKeyExists, "idempotency key %q already exists", key)
}

func ErrIdempotencyKeyNotFound(key string) *errdefs.Error {
	return errdefs.NotFoundf(CodeIdempotencyKeyNotFound, "idempotency key %q not found", key)
}

// Same key, different payload — a client bug that must surface.
func ErrIdempotencyKeyReused(key string) *errdefs.Error {
	return errdefs.Validationf(codes.IdempotencyKeyReused,
		"idempotency key %q was already used with a different request", key)
}

func ErrInvalidRelation(r TransactionRelation) *errdefs.Error {
	return errdefs.Validationf(codes.InvalidRelation, "relation %q is not valid", r)
}

func ErrRelationWithoutParent(r TransactionRelation) *errdefs.Error {
	return errdefs.Validationf(codes.RelationWithoutParent,
		"relation %q requires a parent transaction", r)
}
