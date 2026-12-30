// Package domain holds payments' rules, free of storage and transport.
package domain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/codes"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type Status string

const (
	StatusRequested  Status = "requested"
	StatusProcessing Status = "processing"
	StatusSettled    Status = "settled"
	StatusFailed     Status = "failed"
	StatusCancelled  Status = "cancelled"
)

const MaxIdempotencyKey = 255

// Intent is what a caller asked payments to do. It never changes; where it
// stands is derived from the hold and the result recorded after it.
type Intent struct {
	ID             uuid.UUID
	IdempotencyKey string
	RequestHash    string
	Rail           string
	Kind           string
	Amount         int64
	Currency       string
	DebitAccount   uuid.UUID
	CreditAccount  uuid.UUID
	CreatedAt      time.Time

	LedgerTransactionID *uuid.UUID
	Status              Status
	Reason              string
}

func (i Intent) Validate() error {
	switch {
	case i.IdempotencyKey == "":
		return errdefs.Validationf(codes.IdempotencyKeyRequired, "an idempotency key is required")
	case len(i.IdempotencyKey) > MaxIdempotencyKey:
		return errdefs.Validationf(codes.IdempotencyKeyTooLong, "idempotency key is longer than %d", MaxIdempotencyKey)
	case i.Rail == "":
		return errdefs.Validationf(codes.RailRequired, "a rail is required")
	case i.Kind == "":
		return errdefs.Validationf(codes.KindRequired, "a kind is required")
	case i.Amount <= 0:
		return errdefs.Validationf(codes.InvalidAmount, "amount must be positive, got %d", i.Amount)
	case i.DebitAccount == i.CreditAccount:
		return errdefs.Validationf(codes.SameAccount, "debit and credit account are the same")
	}
	return nil
}

// Hash identifies the request, so a key reused for a different one is refused.
func (i Intent) Hash() string {
	h := sha256.New()
	var n [8]byte
	for _, p := range []string{i.Rail, i.Kind, strconv.FormatInt(i.Amount, 10), i.DebitAccount.String(), i.CreditAccount.String()} {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LedgerKey is the idempotency key of the intent's hold in the ledger, so
// placing it again after a crash finds the same hold.
func (i Intent) LedgerKey() string { return "payments:" + i.ID.String() }

const (
	CommandInitiate = "initiate"
	CommandCancel   = "cancel"
	CommandRefund   = "refund"
)

// RailCommand is something payments has to tell a rail, queued in the same
// transaction as the fact that needs it and sent by the relay.
type RailCommand struct {
	ID               uuid.UUID
	Command          string // initiate, cancel, refund
	Rail             string
	IntentID         uuid.UUID
	OriginalIntentID *uuid.UUID // refund only: the payment refunded
	Amount           int64
	Currency         string // initiate only
	Kind             string // initiate only
	AttemptCount     int
	LastError        *string
	CreatedAt        time.Time
}

func ErrIntentNotFound(id uuid.UUID) *errdefs.Error {
	return errdefs.NotFoundf(codes.PaymentNotFound, "payment %s not found", id)
}

func ErrUnknownRail(rail string) *errdefs.Error {
	return errdefs.Validationf(codes.UnknownRail, "unknown rail %q", rail)
}

func ErrKeyReused(key string) *errdefs.Error {
	return errdefs.Conflictf(codes.IdempotencyKeyReused, "idempotency key %q was used for a different payment", key)
}
