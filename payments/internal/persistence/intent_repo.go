// Package persistence stores payments' records in the payments schema.
package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type IntentRepo struct{ db *database.DB }

func NewIntentRepo(db *database.DB) *IntentRepo { return &IntentRepo{db: db} }

const intentColumns = `id, idempotency_key, request_hash, rail, kind, amount, currency,
	debit_account, credit_account, parent_intent_id, created_at, ledger_transaction_id, status, COALESCE(reason, '')`

func scanIntent(row interface{ Scan(...any) error }, i *domain.Intent) error {
	return row.Scan(&i.ID, &i.IdempotencyKey, &i.RequestHash, &i.Rail, &i.Kind, &i.Amount, &i.Currency,
		&i.DebitAccount, &i.CreditAccount, &i.ParentIntentID, &i.CreatedAt, &i.LedgerTransactionID, &i.Status, &i.Reason)
}

// Create records an intent under its idempotency key. If the key is taken it
// returns the existing intent with created false; the caller compares hashes.
func (r *IntentRepo) Create(ctx context.Context, i domain.Intent) (*domain.Intent, bool, error) {
	var id uuid.UUID
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO payments.intents (idempotency_key, request_hash, rail, kind, amount, currency, debit_account, credit_account, parent_intent_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id`,
		i.IdempotencyKey, i.RequestHash, i.Rail, i.Kind, i.Amount, i.Currency, i.DebitAccount, i.CreditAccount, i.ParentIntentID,
	).Scan(&id)
	created := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, errdefs.Internalf(err, "create intent")
	}
	got, err := r.get(ctx, `idempotency_key = $1`, i.IdempotencyKey)
	if err != nil {
		return nil, false, err
	}
	return got, created, nil
}

func (r *IntentRepo) Get(ctx context.Context, id uuid.UUID) (*domain.Intent, error) {
	i, err := r.get(ctx, `id = $1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrIntentNotFound(id)
	}
	return i, err
}

func (r *IntentRepo) get(ctx context.Context, where string, arg any) (*domain.Intent, error) {
	var i domain.Intent
	err := scanIntent(r.db.QueryRowContext(ctx, `SELECT `+intentColumns+` FROM payments.intents_current WHERE `+where, arg), &i)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil {
		return nil, errdefs.Internalf(err, "get intent")
	}
	return &i, nil
}

// PlaceHold records the intent's ledger hold and queues the command that
// tells the rail, in one transaction: a hold row always means a command.
// Recording the same hold again is a no-op.
func (r *IntentRepo) PlaceHold(ctx context.Context, intentID, ledgerTxID uuid.UUID, cmd domain.RailCommand) error {
	return r.db.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO payments.intent_holds (intent_id, ledger_transaction_id) VALUES ($1, $2)
			ON CONFLICT (intent_id) DO NOTHING`, intentID, ledgerTxID); err != nil {
			return errdefs.Internalf(err, "record hold")
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO payments.rail_commands (command, rail, intent_id, original_intent_id, amount, currency, kind)
			VALUES ($1, $2, $3, $4, $5, NULLIF($6, ''), NULLIF($7, ''))
			ON CONFLICT (command, intent_id) DO NOTHING`,
			cmd.Command, cmd.Rail, cmd.IntentID, cmd.OriginalIntentID, cmd.Amount, cmd.Currency, cmd.Kind); err != nil {
			return errdefs.Internalf(err, "queue rail command")
		}
		return nil
	})
}

// Finish records how an intent ended. The first result stands; a later one
// for the same intent is ignored.
func (r *IntentRepo) Finish(ctx context.Context, id uuid.UUID, result domain.Status, reason string) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO payments.intent_results (intent_id, result, reason) VALUES ($1, $2, NULLIF($3, ''))
		ON CONFLICT (intent_id) DO NOTHING`, id, result, reason)
	if err != nil {
		return errdefs.Internalf(err, "finish intent")
	}
	return nil
}

// RequestCancel queues the cancel command for an intent. Asking twice is a
// no-op: the command is the record of the request.
func (r *IntentRepo) RequestCancel(ctx context.Context, i *domain.Intent) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO payments.rail_commands (command, rail, intent_id, amount)
		VALUES ('cancel', $1, $2, $3)
		ON CONFLICT (command, intent_id) DO NOTHING`, i.Rail, i.ID, i.Amount)
	if err != nil {
		return errdefs.Internalf(err, "queue cancel")
	}
	return nil
}

// Requested pages, by id after `after`, through intents still without a
// hold that were created before `before`: the ones a crash or a failed
// ledger call left behind.
func (r *IntentRepo) Requested(ctx context.Context, before time.Time, after uuid.UUID, limit int) ([]*domain.Intent, error) {
	return r.list(ctx, `status = 'requested' AND created_at < $1 AND id > $2 ORDER BY id LIMIT $3`, before, after, limit)
}

// Waiting pages, by id after `after`, through payments (not refunds) still
// waiting for their rail that were created before `before` and have no
// cancel queued.
func (r *IntentRepo) Waiting(ctx context.Context, before time.Time, after uuid.UUID, limit int) ([]*domain.Intent, error) {
	return r.list(ctx, `status = 'processing' AND parent_intent_id IS NULL AND created_at < $1 AND id > $2
		AND NOT EXISTS (SELECT 1 FROM payments.rail_commands c WHERE c.intent_id = intents_current.id AND c.command = 'cancel')
		ORDER BY id LIMIT $3`, before, after, limit)
}

func (r *IntentRepo) list(ctx context.Context, where string, args ...any) ([]*domain.Intent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+intentColumns+` FROM payments.intents_current WHERE `+where, args...)
	if err != nil {
		return nil, errdefs.Internalf(err, "list intents")
	}
	defer rows.Close()
	var out []*domain.Intent
	for rows.Next() {
		var i domain.Intent
		if err := scanIntent(rows, &i); err != nil {
			return nil, errdefs.Internalf(err, "scan intent")
		}
		out = append(out, &i)
	}
	if err := rows.Err(); err != nil {
		return nil, errdefs.Internalf(err, "list intents")
	}
	return out, nil
}

// ByLedgerRange returns the intents whose hold is a ledger transaction with an
// id after `after` and up to `through` (nil: no upper bound), by that id.
func (r *IntentRepo) ByLedgerRange(ctx context.Context, after uuid.UUID, through *uuid.UUID) ([]*domain.Intent, error) {
	return r.list(ctx, `ledger_transaction_id > $1 AND ($2::uuid IS NULL OR ledger_transaction_id <= $2)
		ORDER BY ledger_transaction_id`, after, through)
}

// ByIDs returns the intents with the given ids; missing ones are left out.
func (r *IntentRepo) ByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*domain.Intent, error) {
	got, err := r.list(ctx, `id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]*domain.Intent, len(got))
	for _, i := range got {
		out[i.ID] = i
	}
	return out, nil
}

// Processing pages the intents still waiting for their rail, created before
// `before`, by id.
func (r *IntentRepo) Processing(ctx context.Context, before time.Time, after uuid.UUID, limit int) ([]*domain.Intent, error) {
	return r.list(ctx, `status = 'processing' AND created_at < $1 AND id > $2 ORDER BY id LIMIT $3`, before, after, limit)
}
