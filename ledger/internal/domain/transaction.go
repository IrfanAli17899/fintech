package domain

import (
	"bytes"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

type TransactionKind string
type TransactionStatus string
type EntryDirection string
type TransactionRelation string

const (
	TransactionStatusPending TransactionStatus = "pending"
	TransactionStatusPosted  TransactionStatus = "posted"
	TransactionStatusVoided  TransactionStatus = "voided"

	EntryDirectionDebit  EntryDirection = "debit"
	EntryDirectionCredit EntryDirection = "credit"

	RelationCaptures TransactionRelation = "captures"
	RelationReverses TransactionRelation = "reverses"
)

var validTransactionStatus = map[TransactionStatus]bool{
	TransactionStatusPending: true, TransactionStatusPosted: true,
	TransactionStatusVoided: true,
}

var validEntryDirection = map[EntryDirection]bool{
	EntryDirectionCredit: true, EntryDirectionDebit: true,
}

// MaxAmount caps a single entry at 1e15 minor units (10 trillion PKR).
// would be needed to wrap, far beyond any realistic transaction.
// each entry is capped at 10^5 and to overflow int64 you need at least
// ~92K such entries which is not realistic
const (
	MaxEntryAmount int64 = 1_000_000_000_000_000
	DefaultHoldTTL       = 7 * 24 * time.Hour
	// RailInternal is the rail for money that never leaves the ledger.
	RailInternal = "internal"
	// SettlementGrace is added to a rail's settlement delay when deriving a
	// deferred transaction's expiry, so a slow provider isn't voided prematurely.
	SettlementGrace = 48 * time.Hour
)

type Transaction struct {
	ID             uuid.UUID
	IdempotencyKey string
	Kind           TransactionKind
	Relation       *TransactionRelation
	ParentID       *uuid.UUID
	Status         TransactionStatus
	StatusReason   *string
	ExpiresAt      *time.Time
	// ExpiresAfter, when ExpiresAt is unset, has storage set the expiry to its
	// own clock plus this duration, so every stored time comes from one clock.
	ExpiresAfter time.Duration
	CreatedAt    time.Time
	PostedAt     *time.Time
	Entries      []Entry
	Summary      TransactionSummary

	// Description and Metadata are the caller's, for display and reporting;
	// the ledger never reads them.
	Description string
	Metadata    map[string]string
	// EffectiveAt is the business date the caller says the transaction
	// belongs to (a bill entered Monday for Friday's visit). Unset means the
	// time it is recorded. CreatedAt and PostedAt stay the ledger's own times.
	EffectiveAt *time.Time

	Rail    string // empty = internal
	RailRef string // provider reference set by the rail
}

type Entry struct {
	ID            uuid.UUID
	TransactionID uuid.UUID
	AccountID     uuid.UUID
	Amount        int64
	Direction     EntryDirection
	CreatedAt     time.Time
}

// RailBacked reports whether money in t moved through an external rail, which
// then owns its settlement, cancellation and refunds.
func (t Transaction) RailBacked() bool {
	return t.Rail != "" && t.Rail != RailInternal
}

func SortIDs(ids []uuid.UUID) {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
}

func (t Transaction) AccountIDs() []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(t.Entries))
	for _, e := range t.Entries {
		ids = append(ids, e.AccountID)
	}
	SortIDs(ids)
	return slices.Compact(ids)
}

func (t Transaction) SumsByAccount() map[uuid.UUID]AccountSums {
	sums := make(map[uuid.UUID]AccountSums)
	isPending := t.Status == TransactionStatusPending
	for _, e := range t.Entries {
		s := sums[e.AccountID]

		debitTarget, creditTarget := &s.Debits, &s.Credits
		if isPending {
			debitTarget, creditTarget = &s.PendingDebits, &s.PendingCredits
		}

		if e.Direction == EntryDirectionDebit {
			*debitTarget += e.Amount
		} else {
			*creditTarget += e.Amount
		}
		sums[e.AccountID] = s
	}
	return sums
}

func (k TransactionKind) Valid() bool {
	return k != "" && len(k) <= 64
}

func (s TransactionStatus) Valid() bool {
	return validTransactionStatus[s]
}

func (d EntryDirection) Valid() bool {
	return validEntryDirection[d]
}

func (r TransactionRelation) Valid() bool {
	return r == RelationCaptures || r == RelationReverses
}

func (t Transaction) Validate() error {
	switch {
	case !t.Kind.Valid():
		return ErrInvalidTransactionKind(t.Kind)
	case t.IdempotencyKey == "":
		return ErrIdempotencyKeyRequired()
	case len(t.Entries) < 2:
		return ErrTooFewEntries(len(t.Entries))
	case t.Status != TransactionStatusPending && t.Status != TransactionStatusPosted:
		return ErrInvalidTransactionStatus(t.Status)
	case t.Relation != nil && !t.Relation.Valid():
		return ErrInvalidRelation(*t.Relation)
	case t.Relation != nil && t.ParentID == nil:
		return ErrRelationWithoutParent(*t.Relation)
	case len(t.Description) > MaxDescription:
		return ErrDescriptionTooLong(len(t.Description))
	}
	if err := validMetadata(t.Metadata); err != nil {
		return err
	}

	var debits, credits int64
	net := make(map[uuid.UUID]int64, len(t.Entries))

	for _, e := range t.Entries {
		if !e.Direction.Valid() {
			return ErrInvalidEntryDirection(e.Direction)
		}
		if e.Amount <= 0 {
			return ErrInvalidAmount(e.Amount)
		}
		if e.Amount > MaxEntryAmount {
			return ErrAmountTooLarge(e.Amount)
		}
		if e.Direction == EntryDirectionDebit {
			debits += e.Amount
			net[e.AccountID] -= e.Amount
		} else {
			credits += e.Amount
			net[e.AccountID] += e.Amount
		}
	}

	// double-entry ledger constraint check, all debits should be equal to all credits.
	if debits != credits {
		return ErrTransactionUnbalanced(debits, credits)
	}

	// check if an account has real money movement instead of just equal credit/debit which causes it
	// to land to same account state, then there is no reason to log it.
	for id, n := range net {
		if n == 0 {
			return ErrAccountNetZero(id)
		}
	}

	return nil
}

// Hash identifies the request for idempotency: everything the caller chose,
// so a key reused with a different request is refused, not replayed.
func (t Transaction) Hash() string {
	legs := make([]string, len(t.Entries))
	for i, e := range t.Entries {
		legs[i] = fmt.Sprintf("%s|%s|%d", e.AccountID, e.Direction, e.Amount)
	}
	sort.Strings(legs)
	tags := make([]string, 0, len(t.Metadata))
	for k, v := range t.Metadata {
		tags = append(tags, k+"="+v)
	}
	sort.Strings(tags)
	effective := ""
	if t.EffectiveAt != nil {
		effective = t.EffectiveAt.UTC().Format(time.RFC3339Nano)
	}
	parts := []string{string(t.Kind), string(t.Status), t.Rail, t.Description, strings.Join(tags, "\x1e"), effective}
	return HashOf(append(parts, legs...)...)
}

// EffectiveAtSkew is how far ahead of the database's clock an effective date
// may be: callers' clocks drift a little; the future is not a business date.
const EffectiveAtSkew = time.Minute

// CheckEffectiveAt refuses a business date in the future, or older than
// maxBackdate, measured against now from the database's clock.
func CheckEffectiveAt(effective, now time.Time, maxBackdate time.Duration) error {
	switch {
	case effective.After(now.Add(EffectiveAtSkew)):
		return ErrEffectiveAtInFuture(effective)
	case effective.Before(now.Add(-maxBackdate)):
		return ErrEffectiveAtTooOld(effective, maxBackdate)
	}
	return nil
}

const (
	MaxDescription   = 500
	MaxMetadataKeys  = 20
	MaxMetadataKey   = 64
	MaxMetadataValue = 500
)

func validMetadata(m map[string]string) error {
	if len(m) > MaxMetadataKeys {
		return ErrInvalidMetadata(fmt.Sprintf("at most %d keys, got %d", MaxMetadataKeys, len(m)))
	}
	for k, v := range m {
		switch {
		case k == "" || len(k) > MaxMetadataKey:
			return ErrInvalidMetadata(fmt.Sprintf("keys are 1 to %d characters, got %q", MaxMetadataKey, k))
		case len(v) > MaxMetadataValue:
			return ErrInvalidMetadata(fmt.Sprintf("value of %q is over %d characters", k, MaxMetadataValue))
		}
	}
	return nil
}

// Total is the value moved by the transaction: the sum of its debits
// (equal to the sum of its credits).
func (t Transaction) Total() int64 {
	var total int64
	for _, e := range t.Entries {
		if e.Direction == EntryDirectionDebit {
			total += e.Amount
		}
	}
	return total
}

// Scaled returns copies of t's legs scaled to amount against what remains of
// each leg after prior children (already maps account → amount consumed).
// Same direction as the original; rounding shortfall goes to the largest leg
// on each side; zero legs are dropped.
func (t Transaction) Scaled(amount int64, already map[uuid.UUID]int64) []Entry {
	var remainingTotal int64
	for _, e := range t.Entries {
		if e.Direction == EntryDirectionDebit {
			remainingTotal += e.Amount - already[e.AccountID]
		}
	}
	out := make([]Entry, 0, len(t.Entries))
	for _, e := range t.Entries {
		remaining := e.Amount - already[e.AccountID]
		out = append(out, Entry{AccountID: e.AccountID, Amount: remaining * amount / remainingTotal, Direction: e.Direction})
	}
	fixShortfall(out, EntryDirectionDebit, amount)
	fixShortfall(out, EntryDirectionCredit, amount)
	return slices.DeleteFunc(out, func(e Entry) bool { return e.Amount == 0 })
}

// Reverse returns entries that undo amount of what remains of t after prior
// reversals (reversed maps account → amount already reversed on that leg).
// Every direction is flipped and each remaining leg is scaled proportionally;
// when amount equals the remaining total every leg reverses exactly, with no rounding.
func (t Transaction) Reverse(amount int64, reversed map[uuid.UUID]int64) []Entry {
	out := t.Scaled(amount, reversed)
	for i := range out {
		if out[i].Direction == EntryDirectionDebit {
			out[i].Direction = EntryDirectionCredit
		} else {
			out[i].Direction = EntryDirectionDebit
		}
	}
	return out
}

// fixShortfall adds any rounding gap on one side to that side's largest entry. // remainder
func fixShortfall(entries []Entry, dir EntryDirection, want int64) {
	var sum int64
	largest := -1
	for i, e := range entries {
		if e.Direction != dir {
			continue
		}
		sum += e.Amount
		if largest < 0 || e.Amount > entries[largest].Amount {
			largest = i
		}
	}
	if largest >= 0 && sum < want {
		entries[largest].Amount += want - sum
	}
}

// Consumed returns how much of t's total has been consumed by children,
// given their per-account sums.
func (t Transaction) Consumed(byAccount map[uuid.UUID]int64) int64 {
	var n int64
	for _, e := range t.Entries {
		if e.Direction == EntryDirectionDebit {
			n += byAccount[e.AccountID]
		}
	}
	return n
}
