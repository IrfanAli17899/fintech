package persistence

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// DecisionRepo records what rails decide and hands those decisions to the
// ledger: decisions are insert-only, deliveries carry the work state.
type DecisionRepo struct{ db database.DBTX }

func NewDecisionRepo(db database.DBTX) *DecisionRepo    { return &DecisionRepo{db: db} }
func (r *DecisionRepo) WithTx(tx *sql.Tx) *DecisionRepo { return &DecisionRepo{db: tx} }

// Record inserts a decision and, when the ledger must act on it, its
// delivery. Recording the same decision again is a no-op; a different one
// under the same (ref, kind, key) is refused.
func (r *DecisionRepo) Record(ctx context.Context, d domain.Decision, deliver bool) error {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO rails.decisions (ref, kind, key, amount, decision, reason)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (ref, kind, key) DO NOTHING`,
		d.Ref, d.Kind, d.Key, d.Amount, d.Verdict, d.Reason)
	if err != nil {
		return errdefs.Internalf(err, "record rail decision")
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var same bool
		err := r.db.QueryRowContext(ctx, `
			SELECT amount = $4 AND decision = $5 FROM rails.decisions
			WHERE ref = $1 AND kind = $2 AND key = $3`, d.Ref, d.Kind, d.Key, d.Amount, d.Verdict).Scan(&same)
		if err != nil {
			return errdefs.Internalf(err, "compare rail decision")
		}
		if !same {
			return fmt.Errorf("decision %s %s %q: %w", d.Ref, d.Kind, d.Key, domain.ErrConflictingRetry)
		}
		return nil
	}
	if !deliver {
		return nil
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO rails.deliveries (ref, kind, key) VALUES ($1, $2, $3)`, d.Ref, d.Kind, d.Key); err != nil {
		return errdefs.Internalf(err, "queue rail decision")
	}
	return nil
}

// Refund returns the refund decided under key, if any.
func (r *DecisionRepo) Refund(ctx context.Context, ref, key string) (*domain.Decision, error) {
	var d domain.Decision
	err := r.db.QueryRowContext(ctx, `
		SELECT ref, kind, key, amount, decision, reason, created_at FROM rails.decisions
		WHERE ref = $1 AND kind = 'refund' AND key = $2`, ref, key).
		Scan(&d.Ref, &d.Kind, &d.Key, &d.Amount, &d.Verdict, &d.Reason, &d.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, errdefs.Internalf(err, "get refund decision")
	}
	return &d, nil
}

// RefundedTotal sums the refunds already settled for an attempt.
func (r *DecisionRepo) RefundedTotal(ctx context.Context, ref string) (int64, error) {
	var total int64
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(amount), 0) FROM rails.decisions
		WHERE ref = $1 AND kind = 'refund' AND decision = 'settled'`, ref).Scan(&total)
	if err != nil {
		return 0, errdefs.Internalf(err, "refunded total")
	}
	return total, nil
}

const deliveryColumns = `d.ref, d.kind, d.key, d.amount, d.decision, d.reason, d.created_at,
	a.rail, a.transaction_id, l.ref IS NOT NULL, l.applied_at, COALESCE(l.attempt_count, 0), l.last_error,
	COALESCE(l.updated_at, d.created_at)`

func scanDelivery(row interface{ Scan(...any) error }, x *domain.Delivery) error {
	return row.Scan(&x.Ref, &x.Kind, &x.Key, &x.Amount, &x.Verdict, &x.Reason, &x.CreatedAt,
		&x.Rail, &x.TransactionID, &x.Delivered, &x.AppliedAt, &x.AttemptCount, &x.LastError, &x.UpdatedAt)
}

func (r *DecisionRepo) query(ctx context.Context, q string, args ...any) ([]domain.Delivery, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, errdefs.Internalf(err, "query rail decisions")
	}
	defer rows.Close()
	var out []domain.Delivery
	for rows.Next() {
		var x domain.Delivery
		if err := scanDelivery(rows, &x); err != nil {
			return nil, errdefs.Internalf(err, "scan rail decision")
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "rail decisions rows")
	}
	return out, nil
}

// ByRefs loads every decision for the given attempts with its delivery
// state, for reconciliation.
func (r *DecisionRepo) ByRefs(ctx context.Context, refs []string) ([]domain.Delivery, error) {
	return r.query(ctx, `
		SELECT `+deliveryColumns+`
		FROM rails.decisions d
		JOIN rails.attempts a ON a.ref = d.ref
		LEFT JOIN rails.deliveries l ON (l.ref, l.kind, l.key) = (d.ref, d.kind, d.key)
		WHERE d.ref = ANY($1)`, refs)
}

// ClaimDue leases undelivered decisions. Rows under a live lease, backing off
// after a failure, or locked by another worker are skipped. Tx-bound only.
func (r *DecisionRepo) ClaimDue(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]domain.Delivery, error) {
	return r.query(ctx, `
		WITH due AS (
			SELECT ref, kind, key FROM rails.deliveries
			WHERE applied_at IS NULL
			  AND (claimed_until IS NULL OR claimed_until < $1)
			  AND (next_attempt_at IS NULL OR next_attempt_at <= $1)
			ORDER BY next_attempt_at NULLS FIRST, created_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		), claimed AS (
			UPDATE rails.deliveries l SET claimed_until = $2, updated_at = now()
			FROM due WHERE (l.ref, l.kind, l.key) = (due.ref, due.kind, due.key)
			RETURNING l.*
		)
		SELECT `+deliveryColumns+`
		FROM claimed l
		JOIN rails.decisions d ON (d.ref, d.kind, d.key) = (l.ref, l.kind, l.key)
		JOIN rails.attempts a ON a.ref = d.ref
		ORDER BY l.created_at`,
		now, now.Add(lease), limit)
}

// MarkApplied records the ledger's ack and releases the lease.
func (r *DecisionRepo) MarkApplied(ctx context.Context, ref string, kind domain.Kind, key string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE rails.deliveries
		SET applied_at = now(), claimed_until = NULL, updated_at = now()
		WHERE ref = $1 AND kind = $2 AND key = $3 AND applied_at IS NULL`, ref, kind, key)
	if err != nil {
		return errdefs.Internalf(err, "mark decision applied")
	}
	return nil
}

// RecordFailure counts a failed apply, backs the row off exponentially (1, 2,
// 4 ... minutes, capped at 6 hours) and releases its lease.
func (r *DecisionRepo) RecordFailure(ctx context.Context, ref string, kind domain.Kind, key, cause string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE rails.deliveries
		SET attempt_count   = attempt_count + 1,
		    next_attempt_at = now() + LEAST(power(2, LEAST(attempt_count, 9)) * interval '1 minute', interval '6 hours'),
		    last_error      = $4,
		    claimed_until   = NULL,
		    updated_at      = now()
		WHERE ref = $1 AND kind = $2 AND key = $3`, ref, kind, key, cause)
	if err != nil {
		return errdefs.Internalf(err, "record delivery failure")
	}
	return nil
}

// Backlog counts decisions the ledger has not applied yet and ages the
// oldest, against the database's clock.
func (r *DecisionRepo) Backlog(ctx context.Context) (unapplied int64, oldest float64, err error) {
	err = r.db.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)
		FROM rails.deliveries WHERE applied_at IS NULL`).Scan(&unapplied, &oldest)
	if err != nil {
		err = errdefs.Internalf(err, "delivery backlog")
	}
	return
}
