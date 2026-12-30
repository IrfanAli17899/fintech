package domain

import (
	"time"

	"github.com/google/uuid"
)

type AttemptState string

const (
	AttemptInitiated AttemptState = "initiated"
	AttemptSettled   AttemptState = "settled"
	AttemptBounced   AttemptState = "bounced"
	AttemptCancelled AttemptState = "cancelled"
)

// Attempt is one movement of money through an external rail, as the ledger
// asked for it. It never changes; State is derived from its decisions.
// TransactionID is a correlation id only.
type Attempt struct {
	Ref           string
	Rail          string
	TransactionID uuid.UUID
	Amount        int64
	Currency      string
	State         AttemptState
	CreatedAt     time.Time
}
