package domain

import (
	"github.com/irfanali17899/fintech/ledger/codes"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

// product vocabulary used by these tests; the ledger itself has no opinion
const (
	kindTopup  TransactionKind = "topup"
	kindRefund TransactionKind = "refund"
)

func ptr[T any](v T) *T { return &v }

func entry(acc uuid.UUID, amt int64, dir EntryDirection) Entry {
	return Entry{AccountID: acc, Amount: amt, Direction: dir}
}

func validTxn(a, b uuid.UUID) Transaction {
	return Transaction{
		Kind:           kindTopup,
		Status:         TransactionStatusPosted,
		IdempotencyKey: "k1",
		Entries: []Entry{
			entry(a, 1000, EntryDirectionDebit),
			entry(b, 1000, EntryDirectionCredit),
		},
	}
}

func TestTransaction_Validate(t *testing.T) {
	a, b := uuid.New(), uuid.New()

	tests := []struct {
		name     string
		mutate   func(*Transaction)
		wantCode string
	}{
		{"valid posted", func(*Transaction) {}, ""},
		{"valid pending", func(x *Transaction) { x.Status = TransactionStatusPending }, ""},
		{"any product kind is valid", func(x *Transaction) { x.Kind = "pharmacy_sale" }, ""},
		{"empty kind", func(x *Transaction) { x.Kind = "" }, codes.InvalidTransactionKind},
		{"blank kind", func(x *Transaction) { x.Kind = "   " }, codes.InvalidTransactionKind},
		{"control character in kind", func(x *Transaction) { x.Kind = "pay\x00ment" }, codes.InvalidTransactionKind},
		{"kind too long", func(x *Transaction) { x.Kind = TransactionKind(strings.Repeat("x", 65)) }, codes.InvalidTransactionKind},
		{"empty status", func(x *Transaction) { x.Status = "" }, codes.InvalidTransactionStatus},
		{"voided not allowed as input", func(x *Transaction) { x.Status = TransactionStatusVoided }, codes.InvalidTransactionStatus},
		{"relation without parent", func(x *Transaction) { x.Relation = ptr(RelationReverses) }, codes.RelationWithoutParent},
		{"bad relation", func(x *Transaction) {
			x.ParentID, x.Relation = ptr(uuid.New()), ptr(TransactionRelation("owns"))
		}, codes.InvalidRelation},
		{"valid relation with parent", func(x *Transaction) {
			x.ParentID, x.Relation = ptr(uuid.New()), ptr(RelationCaptures)
		}, ""},
		{"missing key", func(x *Transaction) { x.IdempotencyKey = "" }, codes.IdempotencyKeyRequired},
		{"one entry", func(x *Transaction) { x.Entries = x.Entries[:1] }, codes.TooFewEntries},
		{"bad direction", func(x *Transaction) { x.Entries[0].Direction = "up" }, codes.InvalidEntryDirection},
		{"zero amount", func(x *Transaction) { x.Entries[0].Amount = 0 }, codes.InvalidAmount},
		{"negative amount", func(x *Transaction) { x.Entries[1].Amount = -5 }, codes.InvalidAmount},
		{"amount too large", func(x *Transaction) {
			x.Entries[0].Amount, x.Entries[1].Amount = MaxEntryAmount+1, MaxEntryAmount+1
		}, codes.AmountTooLarge},
		{"unbalanced", func(x *Transaction) { x.Entries[1].Amount = 999 }, codes.TransactionUnbalanced},
		{"account on both sides", func(x *Transaction) {
			x.Entries = []Entry{
				entry(a, 300, EntryDirectionDebit), entry(a, 200, EntryDirectionCredit),
				entry(uuid.New(), 100, EntryDirectionCredit),
			}
		}, codes.DuplicateAccount},
		{"account twice on one side", func(x *Transaction) {
			x.Entries = []Entry{
				entry(a, 100, EntryDirectionDebit), entry(a, 100, EntryDirectionDebit),
				entry(b, 200, EntryDirectionCredit),
			}
		}, codes.DuplicateAccount},
		{"too many entries", func(x *Transaction) {
			x.Entries = []Entry{entry(a, MaxEntries, EntryDirectionDebit)}
			for range MaxEntries {
				x.Entries = append(x.Entries, entry(uuid.New(), 1, EntryDirectionCredit))
			}
		}, codes.TooManyEntries},
		{"three legs balanced", func(x *Transaction) {
			x.Entries = []Entry{
				entry(a, 1000, EntryDirectionDebit),
				entry(b, 900, EntryDirectionCredit),
				entry(uuid.New(), 100, EntryDirectionCredit),
			}
		}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			x := validTxn(a, b)
			tc.mutate(&x)
			err := x.Validate()
			if tc.wantCode == "" && err != nil {
				t.Fatalf("expected valid, got %v", err)
			}
			if tc.wantCode != "" && !errdefs.Is(err, tc.wantCode) {
				t.Fatalf("want %s, got %v", tc.wantCode, err)
			}
		})
	}
}

func TestTransaction_AccountIDs_SortedUnique(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	x := Transaction{Entries: []Entry{
		entry(b, 1, EntryDirectionDebit), entry(a, 1, EntryDirectionCredit), entry(b, 1, EntryDirectionDebit),
	}}
	ids := x.AccountIDs()
	if len(ids) != 2 {
		t.Fatalf("want 2 unique ids, got %d", len(ids))
	}
	if string(ids[0][:]) > string(ids[1][:]) {
		t.Fatal("ids not sorted")
	}
}

func TestTransaction_Hash_OrderInsensitive(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	x := validTxn(a, b)
	y := validTxn(a, b)
	y.Entries[0], y.Entries[1] = y.Entries[1], y.Entries[0]
	if x.Hash() != y.Hash() {
		t.Fatal("entry order changed the hash")
	}
	y.Entries[0].Amount++
	y.Entries[1].Amount++
	if x.Hash() == y.Hash() {
		t.Fatal("different payload produced same hash")
	}
}

func TestTransaction_Hash_CoversEveryCallerChoice(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	base := validTxn(a, b)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for name, change := range map[string]func(*Transaction){
		"parent":        func(x *Transaction) { x.ParentID = ptr(uuid.New()) },
		"relation":      func(x *Transaction) { x.Relation = ptr(RelationReverses) },
		"expires_at":    func(x *Transaction) { x.ExpiresAt = &at },
		"expires_after": func(x *Transaction) { x.ExpiresAfter = time.Hour },
		"effective_at":  func(x *Transaction) { x.EffectiveAt = &at },
		"metadata":      func(x *Transaction) { x.Metadata = map[string]string{"k": "v"} },
	} {
		x := validTxn(a, b)
		change(&x)
		if x.Hash() == base.Hash() {
			t.Errorf("%s does not change the hash", name)
		}
	}
}

func TestHashOf_NoCraftedCollisions(t *testing.T) {
	if HashOf("a\x1fb", "c") == HashOf("a", "b\x1fc") {
		t.Fatal("separator inside a part collides")
	}
	x := Transaction{Metadata: map[string]string{"a": "b\x1ec=d"}}
	y := Transaction{Metadata: map[string]string{"a": "b", "c": "d"}}
	if x.Hash() == y.Hash() {
		t.Fatal("metadata values can forge extra tags")
	}
}

func TestTransaction_SumsByAccount_RoutesByStatus(t *testing.T) {
	a, b := uuid.New(), uuid.New()

	posted := validTxn(a, b).SumsByAccount()
	if posted[a].Debits != 1000 || posted[b].Credits != 1000 || posted[a].PendingDebits != 0 {
		t.Fatalf("posted sums wrong: %+v", posted)
	}

	p := validTxn(a, b)
	p.Status = TransactionStatusPending
	pending := p.SumsByAccount()
	if pending[a].PendingDebits != 1000 || pending[b].PendingCredits != 1000 || pending[a].Debits != 0 {
		t.Fatalf("pending sums wrong: %+v", pending)
	}
}

func TestTransaction_Reverse(t *testing.T) {
	ali, shop, fees := uuid.New(), uuid.New(), uuid.New()
	payment := Transaction{Entries: []Entry{
		entry(ali, 120, EntryDirectionDebit),
		entry(shop, 115, EntryDirectionCredit),
		entry(fees, 5, EntryDirectionCredit),
	}}

	byAccount := func(es []Entry) map[uuid.UUID]Entry {
		m := make(map[uuid.UUID]Entry)
		for _, e := range es {
			m[e.AccountID] = e
		}
		return m
	}

	t.Run("full reversal flips every leg exactly", func(t *testing.T) {
		got := byAccount(payment.Reverse(120, nil))
		if got[ali].Amount != 120 || got[ali].Direction != EntryDirectionCredit ||
			got[shop].Amount != 115 || got[shop].Direction != EntryDirectionDebit ||
			got[fees].Amount != 5 || got[fees].Direction != EntryDirectionDebit {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("partial scales and largest leg absorbs rounding", func(t *testing.T) {
		got := byAccount(payment.Reverse(50, nil))
		if got[ali].Amount != 50 || got[shop].Amount != 48 || got[fees].Amount != 2 {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("reverse the rest after a partial is exact per leg", func(t *testing.T) {
		already := map[uuid.UUID]int64{ali: 50, shop: 48, fees: 2}
		got := byAccount(payment.Reverse(70, already))
		if got[ali].Amount != 70 || got[shop].Amount != 67 || got[fees].Amount != 3 {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("result is balanced", func(t *testing.T) {
		for _, amt := range []int64{1, 7, 50, 119, 120} {
			rev := Transaction{Kind: kindRefund, Status: TransactionStatusPosted,
				IdempotencyKey: "k", Entries: payment.Reverse(amt, nil)}
			if err := rev.Validate(); err != nil {
				t.Fatalf("reverse(%d) not valid: %v", amt, err)
			}
		}
	})
}

func TestSummarize(t *testing.T) {
	cases := []struct {
		name       string
		status     TransactionStatus
		raw        TransactionSummary
		settlement string
		remaining  int64
	}{
		{"posted", TransactionStatusPosted, TransactionSummary{Total: 500, Reversed: 200}, "posted", 300},
		{"pending", TransactionStatusPending, TransactionSummary{Total: 500, Captured: 100}, "pending", 400},
		{"voided, nothing captured", TransactionStatusVoided, TransactionSummary{Total: 500}, "voided", 500},
		{"voided after partial capture", TransactionStatusVoided, TransactionSummary{Total: 500, Captured: 300}, SettlementPartiallySettled, 200},
		{"voided after full capture", TransactionStatusVoided, TransactionSummary{Total: 500, Captured: 500}, SettlementSettledViaChildren, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Summarize(c.status, c.raw)
			if s.Settlement != c.settlement || s.Remaining != c.remaining {
				t.Fatalf("settlement=%s remaining=%d, want %s %d", s.Settlement, s.Remaining, c.settlement, c.remaining)
			}
		})
	}
}

func TestUnbalancedCurrencies(t *testing.T) {
	line := func(cur string, typ AccountType, d, c, pd, pc int64) TrialBalanceLine {
		return TrialBalanceLine{Currency: cur, Type: typ, Sums: AccountSums{Debits: d, Credits: c, PendingDebits: pd, PendingCredits: pc}}
	}
	cases := []struct {
		name  string
		lines []TrialBalanceLine
		want  []string
	}{
		{"balanced across types", []TrialBalanceLine{
			line("PKR", AccountAsset, 1000, 0, 0, 0), line("PKR", AccountLiability, 0, 1000, 0, 0),
		}, nil},
		{"balanced in two currencies", []TrialBalanceLine{
			line("PKR", AccountAsset, 1000, 0, 0, 0), line("PKR", AccountLiability, 0, 1000, 0, 0),
			line("SAR", AccountAsset, 50, 0, 0, 0), line("SAR", AccountLiability, 0, 50, 0, 0),
		}, nil},
		// summed globally these cancel: debits 1100 = credits 1100
		{"opposite imbalances in two currencies", []TrialBalanceLine{
			line("PKR", AccountAsset, 1000, 0, 0, 0), line("PKR", AccountLiability, 0, 900, 0, 0),
			line("SAR", AccountAsset, 100, 0, 0, 0), line("SAR", AccountLiability, 0, 200, 0, 0),
		}, []string{"PKR", "SAR"}},
		{"pending imbalance only", []TrialBalanceLine{
			line("PKR", AccountAsset, 1000, 0, 0, 0), line("PKR", AccountLiability, 0, 1000, 300, 0),
		}, []string{"PKR"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := UnbalancedCurrencies(c.lines)
			if len(got) != len(c.want) {
				t.Fatalf("unbalanced = %v, want %v", got, c.want)
			}
			for _, cur := range c.want {
				if _, ok := got[cur]; !ok {
					t.Fatalf("%s not reported: %v", cur, got)
				}
			}
		})
	}
}

func TestCheckEffectiveAt(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	max := 30 * 24 * time.Hour
	for _, c := range []struct {
		name      string
		effective time.Time
		code      string
	}{
		{"now", now, ""},
		{"three days back", now.AddDate(0, 0, -3), ""},
		{"within clock skew ahead", now.Add(30 * time.Second), ""},
		{"tomorrow", now.Add(24 * time.Hour), codes.EffectiveAtInFuture},
		{"past the limit", now.Add(-max - time.Hour), codes.EffectiveAtTooOld},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := CheckEffectiveAt(c.effective, now, max)
			if c.code == "" && err != nil || c.code != "" && !errdefs.Is(err, c.code) {
				t.Fatalf("got %v, want %q", err, c.code)
			}
		})
	}
}

func TestScaled_NeverGivesALegMoreThanItHasLeft(t *testing.T) {
	a, b, c, d := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	hold := Transaction{Entries: []Entry{
		entry(a, 5, EntryDirectionDebit), entry(b, 5, EntryDirectionDebit), entry(c, 5, EntryDirectionDebit),
		entry(d, 15, EntryDirectionCredit),
	}}
	first := hold.Scaled(14, nil)
	already := map[uuid.UUID]int64{}
	for _, e := range first {
		if e.Amount > 5 && e.AccountID != d {
			t.Fatalf("leg given %d of 5: %+v", e.Amount, first)
		}
		already[e.AccountID] += e.Amount
	}
	rest := hold.Scaled(1, already)
	var debits, credits int64
	for _, e := range rest {
		if e.Amount <= 0 {
			t.Fatalf("non-positive leg after rounding: %+v", rest)
		}
		if e.Direction == EntryDirectionDebit {
			debits += e.Amount
		} else {
			credits += e.Amount
		}
	}
	if debits != 1 || credits != 1 {
		t.Fatalf("remaining 1 split as %d/%d: %+v", debits, credits, rest)
	}
}

func TestScaled_LargeAmountsDoNotOverflow(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	hold := Transaction{Entries: []Entry{
		entry(a, MaxEntryAmount/2, EntryDirectionDebit), entry(b, MaxEntryAmount/2, EntryDirectionDebit),
		entry(c, MaxEntryAmount, EntryDirectionCredit),
	}}
	want := MaxEntryAmount - 7
	var debits, credits int64
	for _, e := range hold.Scaled(want, nil) {
		if e.Amount <= 0 {
			t.Fatalf("overflowed: %+v", e)
		}
		if e.Direction == EntryDirectionDebit {
			debits += e.Amount
		} else {
			credits += e.Amount
		}
	}
	if debits != want || credits != want {
		t.Fatalf("got %d/%d, want %d", debits, credits, want)
	}
}
