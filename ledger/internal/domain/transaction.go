package domain

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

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

// MaxEntryAmount caps a single entry at 1e15 minor units; with at most
// MaxEntries legs a side sums to at most 1e17, well inside int64.
const (
	MaxEntryAmount int64 = 1_000_000_000_000_000
	MaxEntries           = 100
	// MaxIdempotencyKey bounds a caller's key; a UUID is 36.
	MaxIdempotencyKey = 255
	DefaultHoldTTL    = 7 * 24 * time.Hour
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

	Rail string // empty = internal
	// ManagedBy is the module that runs this money's lifecycle; only it may
	// capture, void, settle or reverse it. Empty = any caller.
	ManagedBy string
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

// RailTransactionID is the transaction the rail knows this money by: the
// hold for a capture of it (the rail settled the hold), else t itself.
func (t Transaction) RailTransactionID() uuid.UUID {
	if t.Relation != nil && *t.Relation == RelationCaptures && t.ParentID != nil {
		return *t.ParentID
	}
	return t.ID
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

// Valid kinds are 1 to 64 printable characters, not all spaces: they are
// shown on statements and filtered on.
func (k TransactionKind) Valid() bool {
	if len(k) > 64 || strings.TrimSpace(string(k)) == "" {
		return false
	}
	for _, r := range string(k) {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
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
	case len(t.Entries) > MaxEntries:
		return ErrTooManyEntries(len(t.Entries))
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
	seen := make(map[uuid.UUID]bool, len(t.Entries))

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
		// one leg per account: partial captures and reversals scale each leg
		// against what that account has left, which needs one leg to scale
		if seen[e.AccountID] {
			return ErrDuplicateAccount(e.AccountID)
		}
		seen[e.AccountID] = true
		if e.Direction == EntryDirectionDebit {
			debits += e.Amount
		} else {
			credits += e.Amount
		}
	}

	// double-entry ledger constraint check, all debits should be equal to all credits.
	if debits != credits {
		return ErrTransactionUnbalanced(debits, credits)
	}
	return nil
}

// Hash identifies the request for idempotency: everything the caller chose,
// so a key reused with a different request is refused, not replayed.
func (t Transaction) Hash() string {
	stamp := func(at *time.Time) string {
		if at == nil {
			return ""
		}
		return at.UTC().Format(time.RFC3339Nano)
	}
	parent, relation := "", ""
	if t.ParentID != nil {
		parent = t.ParentID.String()
	}
	if t.Relation != nil {
		relation = string(*t.Relation)
	}
	parts := []string{
		string(t.Kind), string(t.Status), t.Rail, t.ManagedBy, t.Description, stamp(t.EffectiveAt),
		parent, relation, stamp(t.ExpiresAt), t.ExpiresAfter.String(),
		strconv.Itoa(len(t.Metadata)),
	}
	for _, k := range slices.Sorted(maps.Keys(t.Metadata)) {
		parts = append(parts, k, t.Metadata[k])
	}
	legs := make([]string, len(t.Entries))
	for i, e := range t.Entries {
		legs[i] = fmt.Sprintf("%s|%s|%d", e.AccountID, e.Direction, e.Amount)
	}
	sort.Strings(legs)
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
// each leg after prior children (already maps account -> amount consumed).
// Each side is split by largest remainder: every leg gets the floor of its
// share, and the units lost to rounding go one each to the legs with the
// largest remainders, so no leg is ever given more than it has left. Same
// direction as the original; zero legs are dropped. amount must not exceed
// what remains.
func (t Transaction) Scaled(amount int64, already map[uuid.UUID]int64) []Entry {
	out := make([]Entry, len(t.Entries))
	for _, dir := range []EntryDirection{EntryDirectionDebit, EntryDirectionCredit} {
		scaleSide(t.Entries, out, dir, amount, already)
	}
	return slices.DeleteFunc(out, func(e Entry) bool { return e.Amount == 0 })
}

func scaleSide(in, out []Entry, dir EntryDirection, amount int64, already map[uuid.UUID]int64) {
	var total uint64
	for _, e := range in {
		if e.Direction == dir {
			total += uint64(e.Amount - already[e.AccountID])
		}
	}
	type share struct {
		i   int
		rem uint64
	}
	var (
		shares []share
		given  uint64
	)
	for i, e := range in {
		if e.Direction != dir {
			continue
		}
		out[i] = Entry{AccountID: e.AccountID, Direction: e.Direction}
		if total == 0 {
			continue
		}
		// remaining*amount can pass 2^63; 128-bit multiply, then divide
		hi, lo := bits.Mul64(uint64(e.Amount-already[e.AccountID]), uint64(amount))
		q, r := bits.Div64(hi, lo, total)
		out[i].Amount = int64(q)
		given += q
		if r > 0 {
			shares = append(shares, share{i, r})
		}
	}
	slices.SortStableFunc(shares, func(a, b share) int { return cmp.Compare(b.rem, a.rem) })
	for k := 0; uint64(amount) > given && k < len(shares); k++ {
		out[shares[k].i].Amount++
		given++
	}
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
