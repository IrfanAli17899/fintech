package persistence

import (
	"context"
	"database/sql"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type OutboxRepo struct{ db database.DBTX }

func NewOutboxRepo(db database.DBTX) *OutboxRepo    { return &OutboxRepo{db: db} }
func (r *OutboxRepo) WithTx(tx *sql.Tx) *OutboxRepo { return &OutboxRepo{db: tx} }

const outboxColumns = `id, command, rail, transaction_id, original_id, amount, COALESCE(currency, ''), COALESCE(kind, ''), attempt_count, last_error, created_at`

func scanOutbox(row interface{ Scan(...any) error }, m *domain.OutboxMessage) error {
	return row.Scan(&m.ID, &m.Command, &m.Rail, &m.TransactionID, &m.OriginalID, &m.Amount, &m.Currency, &m.Kind, &m.AttemptCount, &m.LastError, &m.CreatedAt)
}

// Enqueue adds a command. The same command for the same transaction is queued
// once, so a replayed request never asks the rail twice.
func (r *OutboxRepo) Enqueue(ctx context.Context, m domain.OutboxMessage) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO ledger.outbox (command, rail, transaction_id, original_id, amount, currency, kind)
		VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''))
		ON CONFLICT (command, transaction_id) DO NOTHING`,
		m.Command, m.Rail, m.TransactionID, m.OriginalID, m.Amount, m.Currency, m.Kind)
	if err != nil {
		return errdefs.Internalf(err, "enqueue rail command")
	}
	return nil
}

// ClaimDue leases unsent commands, oldest first, skipping leased, backing-off
// and locked rows.
func (r *OutboxRepo) ClaimDue(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]domain.OutboxMessage, error) {
	rows, err := r.db.QueryContext(ctx, `
		WITH due AS (
			SELECT id FROM ledger.outbox
			WHERE sent_at IS NULL
			  AND (claimed_until IS NULL OR claimed_until < $1)
			  AND (next_attempt_at IS NULL OR next_attempt_at <= $1)
			ORDER BY next_attempt_at NULLS FIRST, created_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		UPDATE ledger.outbox o SET claimed_until = $2
		FROM due WHERE o.id = due.id
		RETURNING o.id, o.command, o.rail, o.transaction_id, o.original_id, o.amount,
		          COALESCE(o.currency, ''), COALESCE(o.kind, ''), o.attempt_count, o.last_error, o.created_at`,
		now, now.Add(lease), limit)
	if err != nil {
		return nil, errdefs.Internalf(err, "claim outbox")
	}
	defer rows.Close()
	var out []domain.OutboxMessage
	for rows.Next() {
		var m domain.OutboxMessage
		if err := scanOutbox(rows, &m); err != nil {
			return nil, errdefs.Internalf(err, "scan outbox")
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "claim outbox rows")
	}
	return out, nil
}

func (r *OutboxRepo) MarkSent(ctx context.Context, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE ledger.outbox SET sent_at = now(), claimed_until = NULL WHERE id = $1`, id); err != nil {
		return errdefs.Internalf(err, "mark outbox sent")
	}
	return nil
}

// RecordFailure backs a command off (1, 2, 4 ... minutes, capped at 1 hour)
// and releases its lease.
func (r *OutboxRepo) RecordFailure(ctx context.Context, id uuid.UUID, cause string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE ledger.outbox
		SET attempt_count   = attempt_count + 1,
		    next_attempt_at = now() + LEAST(power(2, LEAST(attempt_count, 6)) * interval '1 minute', interval '1 hour'),
		    last_error      = $2,
		    claimed_until   = NULL
		WHERE id = $1`, id, cause)
	if err != nil {
		return errdefs.Internalf(err, "record outbox failure")
	}
	return nil
}

// Stuck lists unsent commands that failed at least n times, for reconciliation.
func (r *OutboxRepo) Stuck(ctx context.Context, n int) ([]domain.OutboxMessage, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+outboxColumns+` FROM ledger.outbox WHERE sent_at IS NULL AND attempt_count >= $1 ORDER BY created_at`, n)
	if err != nil {
		return nil, errdefs.Internalf(err, "stuck outbox")
	}
	defer rows.Close()
	var out []domain.OutboxMessage
	for rows.Next() {
		var m domain.OutboxMessage
		if err := scanOutbox(rows, &m); err != nil {
			return nil, errdefs.Internalf(err, "scan outbox")
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Unsent reports whether a command for the transaction still waits to be sent.
func (r *OutboxRepo) Unsent(ctx context.Context, command domain.RailCommand, transactionID uuid.UUID) (bool, error) {
	var unsent bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM ledger.outbox WHERE command = $1 AND transaction_id = $2 AND sent_at IS NULL)`,
		command, transactionID).Scan(&unsent)
	if err != nil {
		return false, errdefs.Internalf(err, "outbox unsent")
	}
	return unsent, nil
}
