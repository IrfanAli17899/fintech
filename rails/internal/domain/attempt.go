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

// Attempt is one movement of money through an external rail, tracked from
// initiation to its final state. TransactionID is a correlation id only.
type Attempt struct {
	Ref           string
	Rail          string
	TransactionID uuid.UUID
	Amount        int64
	Currency      string
	State         AttemptState
	SettleAfter   time.Time
	// SettleIn sets SettleAfter on create: the database's clock plus this.
	SettleIn  time.Duration
	Reason    *string
	CreatedAt time.Time
	UpdatedAt time.Time
}
