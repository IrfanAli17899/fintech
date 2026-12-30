package domain

import (
	"time"

	"github.com/google/uuid"
)

// RailCommand is what the ledger asks a rail to do.
type RailCommand string

const (
	CommandInitiate RailCommand = "initiate"
	CommandCancel   RailCommand = "cancel"
	CommandRefund   RailCommand = "refund"
)

// OutboxMessage is one command for a rail, committed with the transaction it
// is about and sent afterwards by the relay.
type OutboxMessage struct {
	ID            uuid.UUID
	Command       RailCommand
	Rail          string
	TransactionID uuid.UUID  // initiate: the transfer; cancel: the hold; refund: the refund child
	OriginalID    *uuid.UUID // refund only: the transfer refunded
	Amount        int64
	Currency      string
	Kind          TransactionKind
	AttemptCount  int
	LastError     *string
	CreatedAt     time.Time
}
