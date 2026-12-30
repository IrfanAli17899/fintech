package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

type AttemptRepo struct{ db database.DBTX }

func NewAttemptRepo(db database.DBTX) *AttemptRepo    { return &AttemptRepo{db: db} }
func (r *AttemptRepo) WithTx(tx *sql.Tx) *AttemptRepo { return &AttemptRepo{db: tx} }

// the attempt's state is its fate decision, if it has one
const attemptColumns = `a.ref, a.rail, a.transaction_id, a.amount, a.currency,
	COALESCE((SELECT d.decision::text FROM rails.decisions d
	          WHERE d.ref = a.ref AND d.kind IN ('settle', 'cancel')), 'initiated'),
	a.created_at`

func scanAttempt(row interface{ Scan(...any) error }, a *domain.Attempt) error {
	return row.Scan(&a.Ref, &a.Rail, &a.TransactionID, &a.Amount, &a.Currency, &a.State, &a.CreatedAt)
}

// Create inserts an attempt. A retry of the same request is a no-op, which
// makes Initiate idempotent on the transaction id; a retry that differs is
// refused.
func (r *AttemptRepo) Create(ctx context.Context, a domain.Attempt) error {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO rails.attempts (ref, rail, transaction_id, amount, currency)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT DO NOTHING`,
		a.Ref, a.Rail, a.TransactionID, a.Amount, a.Currency)
	if err != nil {
		return errdefs.Internalf(err, "create rail attempt")
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	var same bool
	err = r.db.QueryRowContext(ctx, `
		SELECT ref = $1 AND rail = $2 AND amount = $4 AND currency = $5
		FROM rails.attempts WHERE transaction_id = $3`, a.Ref, a.Rail, a.TransactionID, a.Amount, a.Currency).Scan(&same)
	if err != nil {
		return errdefs.Internalf(err, "compare rail attempt")
	}
	if !same {
		return fmt.Errorf("attempt for %s: %w", a.TransactionID, domain.ErrConflictingRetry)
	}
	return nil
}

// Lock loads the attempt for a ledger transaction and holds its row lock until
// the transaction ends, so every decision about one attempt is serialised.
// Tx-bound only.
func (r *AttemptRepo) Lock(ctx context.Context, transactionID uuid.UUID) (*domain.Attempt, error) {
	var a domain.Attempt
	err := scanAttempt(r.db.QueryRowContext(ctx,
		`SELECT `+attemptColumns+` FROM rails.attempts a WHERE a.transaction_id = $1 FOR UPDATE OF a`, transactionID), &a)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrAttemptNotFound
	}
	if err != nil {
		return nil, errdefs.Internalf(err, "lock rail attempt")
	}
	return &a, nil
}

// Page returns attempts ordered by ref, after afterRef, at most limit.
func (r *AttemptRepo) Page(ctx context.Context, afterRef string, limit int) ([]domain.Attempt, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+attemptColumns+` FROM rails.attempts a WHERE a.ref > $1 ORDER BY a.ref LIMIT $2`, afterRef, limit)
	if err != nil {
		return nil, errdefs.Internalf(err, "page attempts")
	}
	defer rows.Close()

	var out []domain.Attempt
	for rows.Next() {
		var a domain.Attempt
		if err := scanAttempt(rows, &a); err != nil {
			return nil, errdefs.Internalf(err, "scan attempt")
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "page attempts rows")
	}
	return out, nil
}
