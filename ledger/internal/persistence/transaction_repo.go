package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type TransactionRepo struct {
	db database.DBTX
}

func NewTransactionRepo(db database.DBTX) *TransactionRepo {
	return &TransactionRepo{db: db}
}

func (r *TransactionRepo) WithTx(tx *sql.Tx) *TransactionRepo { return &TransactionRepo{db: tx} }

const transactionColumns = `id, kind, relation, status, status_reason, parent_id, rail, COALESCE(managed_by, ''), expires_at, created_at, posted_at, description, metadata, effective_at`

func scanTransaction(row interface{ Scan(...any) error }, t *domain.Transaction) error {
	var meta []byte
	var effective time.Time
	if err := row.Scan(&t.ID, &t.Kind, &t.Relation, &t.Status, &t.StatusReason, &t.ParentID, &t.Rail, &t.ManagedBy, &t.ExpiresAt, &t.CreatedAt, &t.PostedAt, &t.Description, &meta, &effective); err != nil {
		return err
	}
	t.EffectiveAt = &effective
	return decodeMetadata(meta, &t.Metadata)
}

func decodeMetadata(b []byte, m *map[string]string) error {
	*m = nil
	if len(b) == 0 || string(b) == "{}" {
		return nil
	}
	return json.Unmarshal(b, m)
}

func encodeMetadata(m map[string]string) ([]byte, error) {
	if len(m) == 0 {
		return []byte("{}"), nil
	}
	return json.Marshal(m)
}

func (r *TransactionRepo) Create(ctx context.Context, t domain.Transaction) (*domain.Transaction, error) {
	if t.ID == uuid.Nil {
		t.ID = uuid.Must(uuid.NewV7())
	}
	meta, err := encodeMetadata(t.Metadata)
	if err != nil {
		return nil, errdefs.Internalf(err, "encode metadata")
	}
	err = r.db.QueryRowContext(ctx,
		`INSERT INTO ledger.transactions (id, kind, relation, pending, parent_id, rail, expires_at, description, metadata, effective_at, managed_by)
		VALUES ($1, $2, $3, $4, $5, $6,
			COALESCE($7, CASE WHEN $8::bigint > 0 THEN now() + $8::bigint * interval '1 microsecond' END),
			$9, $10, COALESCE($11, now()), NULLIF($12, ''))
		RETURNING created_at, expires_at, effective_at`,
		t.ID, t.Kind, t.Relation, t.Status == domain.TransactionStatusPending, t.ParentID, t.Rail, t.ExpiresAt, t.ExpiresAfter.Microseconds(),
		t.Description, meta, t.EffectiveAt, t.ManagedBy,
	).Scan(&t.CreatedAt, &t.ExpiresAt, &t.EffectiveAt)
	if err != nil {
		return nil, errdefs.Internalf(err, "create transaction")
	}
	if t.Status == domain.TransactionStatusPosted {
		at := t.CreatedAt
		t.PostedAt = &at
	}
	return &t, nil
}

func (r *TransactionRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.Transaction, error) {
	return r.get(ctx, id, false)
}

// LockByID loads the transaction with its row locked; tx-bound only.
func (r *TransactionRepo) LockByID(ctx context.Context, id uuid.UUID) (*domain.Transaction, error) {
	return r.get(ctx, id, true)
}

func (r *TransactionRepo) get(ctx context.Context, id uuid.UUID, lock bool) (*domain.Transaction, error) {
	if lock {
		// every closer locks the row first, so the read below sees any close
		// that committed before the lock was granted
		var x int
		err := r.db.QueryRowContext(ctx, `SELECT 1 FROM ledger.transactions WHERE id = $1 FOR UPDATE`, id).Scan(&x)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrTransactionNotFound(id)
		}
		if err != nil {
			return nil, errdefs.Internalf(err, "lock transaction")
		}
	}
	var t domain.Transaction
	err := scanTransaction(r.db.QueryRowContext(ctx, `SELECT `+transactionColumns+` FROM ledger.transactions_current WHERE id = $1`, id), &t)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrTransactionNotFound(id)
	}
	if err != nil {
		return nil, errdefs.Internalf(err, "get transaction")
	}
	return &t, nil
}

// ChildAmountsByAccount sums, per account, the children of parent with the
// given relation that still claim value: posted captures or reversals, plus
// pending reversals (a rail refund awaiting its outcome still reserves the
// amount). Voided children count for nothing.
func (r *TransactionRepo) ChildAmountsByAccount(ctx context.Context, parentID uuid.UUID, relation domain.TransactionRelation) (map[uuid.UUID]int64, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.account_id, SUM(e.amount)
		FROM ledger.transactions_current t
		JOIN ledger.entries e ON e.transaction_id = t.id
		WHERE t.parent_id = $1 AND t.relation = $2
		  AND t.status IN ('posted', 'pending')
		GROUP BY e.account_id`, parentID, relation)
	if err != nil {
		return nil, errdefs.Internalf(err, "child amounts by account")
	}
	defer rows.Close()

	out := make(map[uuid.UUID]int64)
	for rows.Next() {
		var id uuid.UUID
		var sum int64
		if err := rows.Scan(&id, &sum); err != nil {
			return nil, errdefs.Internalf(err, "scan child amounts")
		}
		out[id] = sum
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "child amounts rows")
	}
	return out, nil
}

// MarkVoided closes a pending transaction with a voids child.
func (r *TransactionRepo) MarkVoided(ctx context.Context, id uuid.UUID, reason *string) error {
	_, err := r.close(ctx, id, "voids", reason)
	return err
}

// MarkPosted closes a pending transaction with a settles child and returns
// when it became posted.
func (r *TransactionRepo) MarkPosted(ctx context.Context, id uuid.UUID) (time.Time, error) {
	return r.close(ctx, id, "settles", nil)
}

func (r *TransactionRepo) close(ctx context.Context, id uuid.UUID, relation string, reason *string) (time.Time, error) {
	var at time.Time
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO ledger.transactions (kind, relation, parent_id, rail, managed_by, reason)
		SELECT $2::text, $2::ledger.transaction_relation, id, rail, managed_by, $3 FROM ledger.transactions WHERE id = $1
		RETURNING created_at`, id, relation, reason).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return at, domain.ErrTransactionNotFound(id)
	}
	if err != nil {
		return at, errdefs.Internalf(err, "close transaction %s", id)
	}
	return at, nil
}

// States loads status and captured amount for the given transactions, keyed by
// id; ids with no transaction are absent. For reconciliation.
func (r *TransactionRepo) States(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]domain.TransactionState, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT t.id, t.status, s.captured, s.total,
			(SELECT a.currency FROM ledger.entries e JOIN ledger.accounts a ON a.id = e.account_id
			 WHERE e.transaction_id = t.id LIMIT 1)
		FROM ledger.transactions_current t
		JOIN ledger.transaction_summaries s ON s.id = t.id
		WHERE t.id = ANY($1)`, ids)
	if err != nil {
		return nil, errdefs.Internalf(err, "transaction states")
	}
	defer rows.Close()

	out := make(map[uuid.UUID]domain.TransactionState, len(ids))
	for rows.Next() {
		var s domain.TransactionState
		if err := rows.Scan(&s.ID, &s.Status, &s.Captured, &s.Total, &s.Currency); err != nil {
			return nil, errdefs.Internalf(err, "scan transaction state")
		}
		out[s.ID] = s
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "transaction states rows")
	}
	return out, nil
}

// PendingRailRefunds returns rail-backed refund children still pending that
// were created before the given time.
func (r *TransactionRepo) PendingRailRefunds(ctx context.Context, before time.Time) ([]domain.Transaction, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+transactionColumns+` FROM ledger.transactions_current
		WHERE relation = 'reverses' AND status = 'pending'
		  AND rail NOT IN ('', 'internal') AND created_at < $1`, before)
	if err != nil {
		return nil, errdefs.Internalf(err, "pending rail refunds")
	}
	defer rows.Close()

	var out []domain.Transaction
	for rows.Next() {
		var t domain.Transaction
		if err := scanTransaction(rows, &t); err != nil {
			return nil, errdefs.Internalf(err, "scan pending rail refund")
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "pending rail refunds rows")
	}
	return out, nil
}

// Now is the database's clock. Jobs take their "now" from it, so every stored
// time and every comparison against one uses the same clock, however far the
// application hosts drift.
func (r *TransactionRepo) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	if err := r.db.QueryRowContext(ctx, `SELECT now()`).Scan(&now); err != nil {
		return now, errdefs.Internalf(err, "database clock")
	}
	return now, nil
}

// NextExpiredHold returns one internal pending transaction past its expiry and
// locks it, skipping rows another worker holds. Rail-backed and managed holds
// are resolved by their rail or their module, never by the clock. Tx-bound only: the caller voids the hold
// in the same transaction, so the lock covers the work.
func (r *TransactionRepo) NextExpiredHold(ctx context.Context, now time.Time) (uuid.UUID, bool, error) {
	var id uuid.UUID
	err := r.db.QueryRowContext(ctx, `
		SELECT id FROM ledger.transactions t
		WHERE pending AND expires_at <= $1 AND rail = 'internal' AND managed_by IS NULL
		  AND NOT EXISTS (SELECT 1 FROM ledger.transactions c
		                  WHERE c.parent_id = t.id AND c.relation IN ('settles', 'voids'))
		  AND NOT EXISTS (SELECT 1 FROM ledger.hold_expiry_retries f
		                  WHERE f.transaction_id = t.id AND f.retry_at > $1)
		ORDER BY expires_at
		LIMIT 1
		FOR UPDATE SKIP LOCKED`, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, errdefs.Internalf(err, "next expired hold")
	}
	return id, true, nil
}

// RecordExpiryFailure notes that expiring a hold failed and when to retry:
// a minute after the first failure, doubling, at most an hour.
func (r *TransactionRepo) RecordExpiryFailure(ctx context.Context, id uuid.UUID, cause string) (int, error) {
	var attempts int
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO ledger.hold_expiry_retries (transaction_id, attempts, last_error, retry_at)
		VALUES ($1, 1, $2, now() + interval '1 minute')
		ON CONFLICT (transaction_id) DO UPDATE SET
			attempts   = hold_expiry_retries.attempts + 1,
			last_error = EXCLUDED.last_error,
			retry_at   = now() + LEAST(interval '1 minute' * power(2, LEAST(hold_expiry_retries.attempts, 6)), interval '1 hour')
		RETURNING attempts`, id, cause).Scan(&attempts)
	if err != nil {
		return 0, errdefs.Internalf(err, "record expiry failure")
	}
	return attempts, nil
}

// ClearExpiryFailure forgets past failures of a hold that has now expired.
func (r *TransactionRepo) ClearExpiryFailure(ctx context.Context, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM ledger.hold_expiry_retries WHERE transaction_id = $1`, id); err != nil {
		return errdefs.Internalf(err, "clear expiry failure")
	}
	return nil
}

// ListByParent returns the direct children of a transaction, oldest first.
func (r *TransactionRepo) ListByParent(ctx context.Context, parentID uuid.UUID) ([]domain.Transaction, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+transactionColumns+` FROM ledger.transactions_current WHERE parent_id = $1 ORDER BY created_at, id`, parentID)
	if err != nil {
		return nil, errdefs.Internalf(err, "list children")
	}
	defer rows.Close()

	var out []domain.Transaction
	for rows.Next() {
		var t domain.Transaction
		if err := scanTransaction(rows, &t); err != nil {
			return nil, errdefs.Internalf(err, "scan child")
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "list children rows")
	}
	return out, nil
}

// Summary returns the raw sums for a transaction; domain.Summarize derives the rest.
func (r *TransactionRepo) Summary(ctx context.Context, id uuid.UUID) (domain.TransactionSummary, error) {
	var s domain.TransactionSummary
	err := r.db.QueryRowContext(ctx,
		`SELECT total, captured, reversed FROM ledger.transaction_summaries WHERE id = $1`, id,
	).Scan(&s.Total, &s.Captured, &s.Reversed)
	if errors.Is(err, sql.ErrNoRows) {
		return s, domain.ErrTransactionNotFound(id)
	}
	if err != nil {
		return s, errdefs.Internalf(err, "transaction summary")
	}
	return s, nil
}
