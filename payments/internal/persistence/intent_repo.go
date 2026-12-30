// Package persistence stores payments' records in the payments schema.
package persistence

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type IntentRepo struct{ db *database.DB }

func NewIntentRepo(db *database.DB) *IntentRepo { return &IntentRepo{db: db} }

const intentColumns = `id, idempotency_key, request_hash, rail, kind, amount, currency,
	debit_account, credit_account, created_at, ledger_transaction_id, status, COALESCE(reason, '')`

func scanIntent(row interface{ Scan(...any) error }, i *domain.Intent) error {
	return row.Scan(&i.ID, &i.IdempotencyKey, &i.RequestHash, &i.Rail, &i.Kind, &i.Amount, &i.Currency,
		&i.DebitAccount, &i.CreditAccount, &i.CreatedAt, &i.LedgerTransactionID, &i.Status, &i.Reason)
}

// Create records an intent under its idempotency key. If the key is taken it
// returns the existing intent with created false; the caller compares hashes.
func (r *IntentRepo) Create(ctx context.Context, i domain.Intent) (*domain.Intent, bool, error) {
	var id uuid.UUID
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO payments.intents (idempotency_key, request_hash, rail, kind, amount, currency, debit_account, credit_account)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id`,
		i.IdempotencyKey, i.RequestHash, i.Rail, i.Kind, i.Amount, i.Currency, i.DebitAccount, i.CreditAccount,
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
			INSERT INTO payments.rail_commands (command, rail, intent_id, amount, currency, kind)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (command, intent_id) DO NOTHING`,
			cmd.Command, cmd.Rail, cmd.IntentID, cmd.Amount, cmd.Currency, cmd.Kind); err != nil {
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
