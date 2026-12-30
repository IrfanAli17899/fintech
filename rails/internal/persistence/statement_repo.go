package persistence

import (
	"context"
	"database/sql"
	"time"

	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

type StatementRepo struct{ db database.DBTX }

func NewStatementRepo(db database.DBTX) *StatementRepo { return &StatementRepo{db: db} }

// Generate imports a statement for rail: one line per settled decision the
// bank has not reported yet, exactly as decided. Returns the lines added.
func (r *StatementRepo) Generate(ctx context.Context, rail string) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO rails.statement_lines (rail, ref, kind, key, amount, currency)
		SELECT a.rail, d.ref, d.kind, d.key, d.amount, a.currency
		FROM rails.decisions d
		JOIN rails.attempts a ON a.ref = d.ref
		WHERE a.rail = $1 AND d.decision = 'settled'
		  AND NOT EXISTS (SELECT 1 FROM rails.statement_lines l
		                  WHERE l.ref = d.ref AND l.kind = d.kind AND l.key = d.key)
		ORDER BY d.created_at`, rail)
	if err != nil {
		return 0, errdefs.Internalf(err, "generate statement")
	}
	return res.RowsAffected()
}

// Add imports one line as given, matched or not.
func (r *StatementRepo) Add(ctx context.Context, l domain.StatementLine) error {
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO rails.statement_lines (rail, ref, kind, key, amount, currency)
		VALUES ($1, $2, $3, $4, $5, $6)`, l.Rail, l.Ref, l.Kind, l.Key, l.Amount, l.Currency); err != nil {
		return errdefs.Internalf(err, "add statement line")
	}
	return nil
}

// Breaks are where the bank and the rail's decisions disagree:
//   - unmatched: a line with no settled decision behind it
//   - amount_mismatch: a line whose amount or currency differs from it
//   - missing: a settled decision before `before` that the rail's latest
//     statement should already show but no line does
func (r *StatementRepo) Breaks(ctx context.Context, before time.Time) ([]domain.StatementBreak, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT 'unmatched', l.rail, l.ref, l.kind, l.key, a.transaction_id, NULL::bigint, l.amount, l.currency
		FROM rails.statement_lines l
		LEFT JOIN rails.decisions d ON d.ref = l.ref AND d.kind = l.kind AND d.key = l.key AND d.decision = 'settled'
		LEFT JOIN rails.attempts a ON a.ref = l.ref
		WHERE d.ref IS NULL
		UNION ALL
		SELECT 'amount_mismatch', l.rail, l.ref, l.kind, l.key, a.transaction_id, d.amount, l.amount, l.currency
		FROM rails.statement_lines l
		JOIN rails.decisions d ON d.ref = l.ref AND d.kind = l.kind AND d.key = l.key AND d.decision = 'settled'
		JOIN rails.attempts a ON a.ref = l.ref
		WHERE l.amount <> d.amount OR l.currency <> a.currency
		UNION ALL
		SELECT 'missing', a.rail, d.ref, d.kind, d.key, a.transaction_id, d.amount, NULL::bigint, a.currency
		FROM rails.decisions d
		JOIN rails.attempts a ON a.ref = d.ref
		JOIN (SELECT rail, max(imported_at) AS last FROM rails.statement_lines GROUP BY rail) s ON s.rail = a.rail
		WHERE d.decision = 'settled' AND d.created_at < LEAST(s.last, $1)
		  AND NOT EXISTS (SELECT 1 FROM rails.statement_lines l
		                  WHERE l.ref = d.ref AND l.kind = d.kind AND l.key = d.key)`, before)
	if err != nil {
		return nil, errdefs.Internalf(err, "statement breaks")
	}
	defer rows.Close()

	var out []domain.StatementBreak
	for rows.Next() {
		var b domain.StatementBreak
		var railAmount, bankAmount sql.NullInt64
		if err := rows.Scan(&b.Reason, &b.Rail, &b.Ref, &b.Kind, &b.Key, &b.TransactionID, &railAmount, &bankAmount, &b.Currency); err != nil {
			return nil, errdefs.Internalf(err, "scan statement break")
		}
		b.RailAmount, b.BankAmount = railAmount.Int64, bankAmount.Int64
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "statement breaks rows")
	}
	return out, nil
}
