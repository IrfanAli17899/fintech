// Package codes lists every error code payments can return to a caller. Like
// the ledger's, it is a leaf: callers branch on a code without importing
// anything else. Renaming one is a breaking change.
package codes

const (
	IdempotencyKeyRequired = "IDEMPOTENCY_KEY_REQUIRED"
	IdempotencyKeyTooLong  = "IDEMPOTENCY_KEY_TOO_LONG"
	IdempotencyKeyReused   = "IDEMPOTENCY_KEY_REUSED"
	RailRequired           = "RAIL_REQUIRED"
	KindRequired           = "KIND_REQUIRED"
	InvalidAmount          = "INVALID_AMOUNT"
	SameAccount            = "SAME_ACCOUNT"
	PaymentNotFound        = "PAYMENT_NOT_FOUND"
	UnknownRail            = "UNKNOWN_RAIL"
	KindReserved           = "KIND_RESERVED"
	PaymentNotSettled      = "PAYMENT_NOT_SETTLED"
	PaymentNotRefundable   = "PAYMENT_NOT_REFUNDABLE"
	PaymentNotCancellable  = "PAYMENT_NOT_CANCELLABLE"
	RailNotReversible      = "RAIL_NOT_REVERSIBLE"
	RailCannotCancel       = "RAIL_CANNOT_CANCEL"
)
