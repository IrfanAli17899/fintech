package domain

import "time"

// FindingKind groups reconciliation findings by what has to happen next.
type FindingKind string

const (
	// posted (or pending) debits and credits across the ledger differ
	FindingTrialBalance FindingKind = "trial_balance"
	// an account's cached balance differs from its entries
	FindingBalanceDrift FindingKind = "balance_drift"
)

// Finding is one thing reconciliation could not make agree.
type Finding struct {
	Kind   FindingKind
	Detail string
}

// ReconciliationReport is one reconciliation run.
type ReconciliationReport struct {
	At           time.Time
	Findings     []Finding
	TrialBalance []TrialBalanceLine // per currency and account type
}

func (r *ReconciliationReport) Add(f Finding) { r.Findings = append(r.Findings, f) }

func (r ReconciliationReport) Clean() bool { return len(r.Findings) == 0 }

// TrialBalanceLine is every entry's sum for one currency and account type.
type TrialBalanceLine struct {
	Currency string
	Type     AccountType
	Sums     AccountSums
}

// UnbalancedCurrencies returns each currency whose debits and credits differ,
// for posted or for pending money, with its totals. The check is per currency:
// summed across currencies, a PKR imbalance and an opposite SAR imbalance
// would cancel out and hide both.
func UnbalancedCurrencies(lines []TrialBalanceLine) map[string]AccountSums {
	totals := map[string]AccountSums{}
	for _, l := range lines {
		t := totals[l.Currency]
		t.Debits += l.Sums.Debits
		t.Credits += l.Sums.Credits
		t.PendingDebits += l.Sums.PendingDebits
		t.PendingCredits += l.Sums.PendingCredits
		totals[l.Currency] = t
	}
	out := map[string]AccountSums{}
	for c, t := range totals {
		if t.Debits != t.Credits || t.PendingDebits != t.PendingCredits {
			out[c] = t
		}
	}
	return out
}
