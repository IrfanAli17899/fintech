package application

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
)

// post runs a validated transaction through account resolution, the overdraft
// check and persistence, and queues the rail's initiate in the same
// transaction. The caller owns the tx, the idempotency claim, and any
// follow-up such as status flips or key linking.
func (s *Service) post(ctx context.Context, r persistence.Stores, t domain.Transaction) (*domain.Transaction, error) {
	if t.ID == uuid.Nil {
		t.ID = uuid.Must(uuid.NewV7())
	}
	accMap, currency, err := s.resolveAccounts(ctx, r, t)
	if err != nil {
		return nil, err
	}
	// Funds first: the check reads Debits+PendingDebits, which don't depend on
	// the status the rail picks, and a rejected post must never reach a rail.
	if err := s.checkFunds(ctx, r, t, accMap); err != nil {
		return nil, err
	}
	initiate, err := s.prepareRail(&t)
	if err != nil {
		return nil, err
	}
	if t.Status == domain.TransactionStatusPending && t.ExpiresAt == nil && t.ExpiresAfter == 0 {
		t.ExpiresAfter = domain.DefaultHoldTTL
	}
	created, err := s.write(ctx, r, t)
	if err != nil || !initiate {
		return created, err
	}
	return created, r.RailCommands.Enqueue(ctx, domain.RailCommand{
		Command: domain.CommandInitiate, Rail: created.Rail, TransactionID: created.ID,
		Amount: created.Total(), Currency: currency, Kind: created.Kind,
	})
}

// resolveAccounts loads every account the transaction touches and enforces
// existence and a single currency.
func (s *Service) resolveAccounts(ctx context.Context, r persistence.Stores, t domain.Transaction) (map[uuid.UUID]domain.Account, string, error) {
	ids := t.AccountIDs()
	accMap, err := r.Accounts.GetByIDs(ctx, ids)
	if err != nil {
		return nil, "", err
	}
	var currency string
	for _, id := range ids {
		acc, ok := accMap[id]
		if !ok {
			return nil, "", domain.ErrAccountNotFound(id)
		}
		if currency == "" {
			currency = acc.Currency
		}
		if acc.Currency != currency {
			return nil, "", domain.ErrCurrencyMismatch(acc.ID, currency, acc.Currency)
		}
	}
	return accMap, currency, nil
}

// prepareRail resolves the transaction's rail and reports whether it must be
// asked to move the money. A rail-backed transfer is pending until the rail
// decides.
func (s *Service) prepareRail(t *domain.Transaction) (bool, error) {
	if t.Rail == "" {
		t.Rail = domain.RailInternal
	}
	rail, ok := s.rails.Get(t.Rail)
	if !ok {
		return false, domain.ErrUnknownRail(t.Rail)
	}
	if !t.RailBacked() || t.ParentID != nil {
		return false, nil // internal, or a child of a transfer the rail already knows
	}
	// nothing would ever settle, void or expire it: rail-backed holds are the
	// rail's to resolve, and an instant rail decides at once
	if t.Status == domain.TransactionStatusPending && rail.Properties().Instant {
		return false, domain.ErrPendingOnInstantRail(t.Rail)
	}
	t.Status = domain.TransactionStatusPending
	if t.ExpiresAt == nil {
		t.ExpiresAfter = rail.Properties().SettlementDelay + domain.SettlementGrace
	}
	return true, nil
}

// checkFunds locks the balance rows of every touched account (ids are sorted,
// so concurrent posts acquire locks in the same order and cannot deadlock) and
// rejects any liability debit that would overdraw.
func (s *Service) checkFunds(ctx context.Context, r persistence.Stores, t domain.Transaction, accMap map[uuid.UUID]domain.Account) error {
	locked, err := r.Balances.LockAndGet(ctx, t.AccountIDs())
	if err != nil {
		return err
	}
	for id, sums := range t.SumsByAccount() {
		acc := accMap[id]
		requested := sums.Debits + sums.PendingDebits
		if requested == 0 || acc.Type != domain.AccountLiability {
			continue
		}
		if available := acc.Type.Balance(locked[id]).Available; available < requested {
			return domain.ErrInsufficientFunds(id, available, requested)
		}
	}
	return nil
}

// write persists the transaction, its entries, and the balance deltas.
func (s *Service) write(ctx context.Context, r persistence.Stores, t domain.Transaction) (*domain.Transaction, error) {
	created, err := r.Transactions.Create(ctx, t)
	if err != nil {
		return nil, err
	}
	for i := range t.Entries {
		t.Entries[i].TransactionID = created.ID
	}
	created.Entries, err = r.Entries.CreateMany(ctx, t.Entries)
	if err != nil {
		return nil, err
	}
	for id, sums := range t.SumsByAccount() {
		if err := r.Balances.Apply(ctx, id, sums); err != nil {
			return nil, err
		}
	}
	created.Summary = domain.Summarize(created.Status, domain.TransactionSummary{Total: created.Total()})
	return created, nil
}

// loadTransaction works with either pool-bound or tx-bound repos.
func (s *Service) loadTransaction(ctx context.Context, txns *persistence.TransactionRepo, ents *persistence.EntryRepo, id uuid.UUID) (*domain.Transaction, error) {
	t, err := txns.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Entries, err = ents.ListByTransaction(ctx, id); err != nil {
		return nil, err
	}
	raw, err := txns.Summary(ctx, id)
	if err != nil {
		return nil, err
	}
	t.Summary = domain.Summarize(t.Status, raw)
	return t, nil
}

func (s *Service) releaseReservation(ctx context.Context, r persistence.Stores, sums map[uuid.UUID]domain.AccountSums) error {
	ids := make([]uuid.UUID, 0, len(sums))
	for id := range sums {
		ids = append(ids, id)
	}
	domain.SortIDs(ids)
	if _, err := r.Balances.LockAndGet(ctx, ids); err != nil {
		return err
	}
	for id, s := range sums {
		if err := r.Balances.ReleasePending(ctx, id, s); err != nil {
			return err
		}
	}
	return nil
}

// closeHold releases whatever h still reserves after its posted captures and
// marks it voided. Void, a Final capture and a capture that consumes the
// whole hold all end a hold this way.
func (s *Service) closeHold(ctx context.Context, r persistence.Stores, h *domain.Transaction, reason *string) error {
	capturedBy, err := r.Transactions.ChildAmountsByAccount(ctx, h.ID, domain.RelationCaptures)
	if err != nil {
		return err
	}
	if remaining := h.Total() - h.Consumed(capturedBy); remaining > 0 {
		rest := domain.Transaction{Entries: h.Scaled(remaining, capturedBy)}
		if err := s.releaseReservation(ctx, r, pendingSums(rest)); err != nil {
			return err
		}
	}
	return r.Transactions.MarkVoided(ctx, h.ID, reason)
}

// lockPending loads a pending transaction with its row locked, plus entries.
func (s *Service) lockPending(ctx context.Context, r persistence.Stores, id uuid.UUID) (*domain.Transaction, error) {
	h, err := r.Transactions.LockByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if h.Status != domain.TransactionStatusPending {
		return nil, domain.ErrTransactionNotPending(h.ID, h.Status)
	}
	h.Entries, err = r.Entries.ListByTransaction(ctx, h.ID)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// pendingSums returns t's per-account sums as if t were pending, i.e. the
// reservation those entries represent.
func pendingSums(t domain.Transaction) map[uuid.UUID]domain.AccountSums {
	t.Status = domain.TransactionStatusPending
	return t.SumsByAccount()
}

// checkManager refuses a change to a managed transaction from anyone but its
// managing module. System work (the outcome worker) acts for the rail.
func checkManager(t *domain.Transaction, caller string, system bool) error {
	if t.ManagedBy != "" && t.ManagedBy != caller && !system {
		return domain.ErrTransactionManaged(t.ID, t.ManagedBy)
	}
	return nil
}

func ptr[T any](v T) *T { return &v }
