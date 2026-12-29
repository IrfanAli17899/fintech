package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

type IdempotencyRepo struct {
	db database.DBTX
}

func NewIdempotencyRepo(db database.DBTX) *IdempotencyRepo {
	return &IdempotencyRepo{db}
}

func (r *IdempotencyRepo) WithTx(tx *sql.Tx) *IdempotencyRepo { return &IdempotencyRepo{db: tx} }

func (r *IdempotencyRepo) Insert(ctx context.Context, scope domain.KeyScope, key, hash string, resourceType domain.ResourceType) (*domain.IdempotencyKey, error) {
	k := domain.IdempotencyKey{
		Scope:        scope,
		Key:          key,
		RequestHash:  hash,
		ResourceType: resourceType,
	}

	// to avoid sql collision in tx which will fail the whole tx for loser/subsequent request and idempotency
	// replay will not be able to proceed
	err := r.db.QueryRowContext(ctx,
		`
		INSERT INTO ledger.idempotency_keys (scope, key, request_hash, resource_type)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (scope, key) DO NOTHING
		RETURNING created_at
		`,
		scope, key, hash, resourceType,
	).Scan(&k.CreatedAt)

	// on conflict will returning will not return created_at and
	// thus empty results on go level can be checked as key already exists as conflict path appeared
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrIdempotencyKeyExists(key)
	}

	if err != nil {
		return nil, errdefs.Internalf(err, "insert idempotency key")
	}

	return &k, nil
}

func (r *IdempotencyRepo) Get(ctx context.Context, scope domain.KeyScope, key string) (*domain.IdempotencyKey, error) {
	k := domain.IdempotencyKey{Scope: scope}

	err := r.db.QueryRowContext(ctx,
		`SELECT key, request_hash, resource_type, resource_id, created_at FROM ledger.idempotency_keys
		WHERE scope = $1 AND key = $2
		`,
		scope, key,
	).Scan(&k.Key, &k.RequestHash, &k.ResourceType, &k.ResourceID, &k.CreatedAt)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrIdempotencyKeyNotFound(key)
	}
	if err != nil {
		return nil, errdefs.Internalf(err, "get idempotency key")
	}

	return &k, nil
}

func (r *IdempotencyRepo) SetResource(ctx context.Context, scope domain.KeyScope, key string, resourceID uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE ledger.idempotency_keys SET resource_id = $3 WHERE scope = $1 AND key = $2`, scope, key, resourceID)
	if err != nil {
		return errdefs.Internalf(err, "set idempotency resource")
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errdefs.Internalf(nil, "idempotency key %s missing on set resource", key)
	}
	return nil
}

// DeleteExpired removes at most limit callers' keys older than ttl by the
// database's clock. System keys are never removed: a repair or a replayed
// outcome must still find them.
func (r *IdempotencyRepo) DeleteExpired(ctx context.Context, ttl time.Duration, limit int) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM ledger.idempotency_keys
		WHERE (scope, key) IN (
			SELECT scope, key FROM ledger.idempotency_keys
			WHERE scope = 'api' AND created_at < now() - $1::bigint * interval '1 microsecond'
			LIMIT $2)`, ttl.Microseconds(), limit)
	if err != nil {
		return 0, errdefs.Internalf(err, "delete expired idempotency keys")
	}
	return res.RowsAffected()
}
