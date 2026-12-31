package persistence

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type RailCommandRepo struct{ db *database.DB }

func NewRailCommandRepo(db *database.DB) *RailCommandRepo { return &RailCommandRepo{db: db} }

func scanRailCommand(row interface{ Scan(...any) error }, m *domain.RailCommand) error {
	return row.Scan(&m.ID, &m.Command, &m.Rail, &m.IntentID, &m.OriginalIntentID, &m.Amount, &m.Currency, &m.Kind, &m.AttemptCount, &m.LastError, &m.CreatedAt)
}

// Now is the database's clock, the only one payments uses.
func (r *RailCommandRepo) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	if err := r.db.QueryRowContext(ctx, `SELECT now()`).Scan(&now); err != nil {
		return now, errdefs.Internalf(err, "now")
	}
	return now, nil
}

// ClaimDue leases unsent commands, oldest first, skipping leased, backing-off
// and locked rows.
func (r *RailCommandRepo) ClaimDue(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]domain.RailCommand, error) {
	rows, err := r.db.QueryContext(ctx, `
		WITH due AS (
			SELECT id FROM payments.rail_commands
			WHERE sent_at IS NULL
			  AND (claimed_until IS NULL OR claimed_until < $1)
			  AND (next_attempt_at IS NULL OR next_attempt_at <= $1)
			ORDER BY next_attempt_at NULLS FIRST, created_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		UPDATE payments.rail_commands o SET claimed_until = $2
		FROM due WHERE o.id = due.id
		RETURNING o.id, o.command, o.rail, o.intent_id, o.original_intent_id, o.amount,
		          COALESCE(o.currency, ''), COALESCE(o.kind, ''), o.attempt_count, o.last_error, o.created_at`,
		now, now.Add(lease), limit)
	if err != nil {
		return nil, errdefs.Internalf(err, "claim rail command")
	}
	defer rows.Close()
	var out []domain.RailCommand
	for rows.Next() {
		var m domain.RailCommand
		if err := scanRailCommand(rows, &m); err != nil {
			return nil, errdefs.Internalf(err, "scan rail command")
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "claim rail command rows")
	}
	return out, nil
}

func (r *RailCommandRepo) MarkSent(ctx context.Context, id uuid.UUID) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE payments.rail_commands SET sent_at = now(), claimed_until = NULL WHERE id = $1`, id); err != nil {
		return errdefs.Internalf(err, "mark rail command sent")
	}
	return nil
}

// RecordFailure backs a command off (1, 2, 4 ... minutes, capped at 1 hour)
// and releases its lease.
func (r *RailCommandRepo) RecordFailure(ctx context.Context, id uuid.UUID, cause string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE payments.rail_commands
		SET attempt_count   = attempt_count + 1,
		    next_attempt_at = now() + LEAST(power(2, LEAST(attempt_count, 6)) * interval '1 minute', interval '1 hour'),
		    last_error      = $2,
		    claimed_until   = NULL
		WHERE id = $1`, id, cause)
	if err != nil {
		return errdefs.Internalf(err, "record rail command failure")
	}
	return nil
}

// Stuck returns unsent commands that have failed at least `failures` times.
func (r *RailCommandRepo) Stuck(ctx context.Context, failures int) ([]domain.RailCommand, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, command, rail, intent_id, original_intent_id, amount,
		       COALESCE(currency, ''), COALESCE(kind, ''), attempt_count, last_error, created_at
		FROM payments.rail_commands
		WHERE sent_at IS NULL AND attempt_count >= $1
		ORDER BY created_at`, failures)
	if err != nil {
		return nil, errdefs.Internalf(err, "stuck rail commands")
	}
	defer rows.Close()
	var out []domain.RailCommand
	for rows.Next() {
		var m domain.RailCommand
		if err := scanRailCommand(rows, &m); err != nil {
			return nil, errdefs.Internalf(err, "scan rail command")
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "stuck rail commands rows")
	}
	return out, nil
}
