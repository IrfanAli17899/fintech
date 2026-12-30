package domain

import (
	"time"

	"github.com/google/uuid"
)

// RailVerb is what the ledger asks a rail to do.
type RailVerb string

const (
	CommandInitiate RailVerb = "initiate"
	CommandCancel   RailVerb = "cancel"
	CommandRefund   RailVerb = "refund"
)

// RailCommand is one command for a rail, committed with the transaction it
// is about and sent afterwards by the relay.
type RailCommand struct {
	ID            uuid.UUID
	Command       RailVerb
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
