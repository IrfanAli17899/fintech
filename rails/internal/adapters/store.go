package adapters

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/rails/internal/domain"
	"github.com/irfanali17899/fintech/rails/internal/persistence"
)

// Store makes every rail write atomic: an attempt and its decisions are
// written together or not at all, under the attempt's row lock.
type Store struct {
	tx        database.TxRunner
	attempts  *persistence.AttemptRepo
	decisions *persistence.DecisionRepo
}

func NewStore(tx database.TxRunner, attempts *persistence.AttemptRepo, decisions *persistence.DecisionRepo) Store {
	return Store{tx: tx, attempts: attempts, decisions: decisions}
}

type txRepos struct {
	attempts  *persistence.AttemptRepo
	decisions *persistence.DecisionRepo
}

// initiate records an attempt, and the decision of a rail that decides at
// once. A retried Initiate is a no-op.
func (s Store) initiate(ctx context.Context, a domain.Attempt, decided *domain.Decision) error {
	return s.tx.InTx(ctx, func(tx *sql.Tx) error {
		r := s.bind(tx)
		if err := r.attempts.Create(ctx, a); err != nil {
			return err
		}
		if decided == nil {
			return nil
		}
		return r.decisions.Record(ctx, *decided, true)
	})
}

// locked runs fn with the attempt's row locked, inside one transaction.
func (s Store) locked(ctx context.Context, transactionID uuid.UUID, fn func(a *domain.Attempt, r txRepos) error) error {
	return s.tx.InTx(ctx, func(tx *sql.Tx) error {
		r := s.bind(tx)
		a, err := r.attempts.Lock(ctx, transactionID)
		if err != nil {
			return err
		}
		return fn(a, r)
	})
}

func (s Store) bind(tx *sql.Tx) txRepos {
	return txRepos{attempts: s.attempts.WithTx(tx), decisions: s.decisions.WithTx(tx)}
}

// decideFate records the attempt's settle or cancel decision for the ledger.
// Deciding the same fate again is a no-op; a different one is ErrWrongState.
func (r txRepos) decideFate(ctx context.Context, a *domain.Attempt, kind domain.Kind, v domain.Verdict, reason *string) error {
	switch a.State {
	case domain.AttemptInitiated:
	case domain.AttemptState(v):
		return nil
	default:
		return domain.ErrWrongState
	}
	return r.decisions.Record(ctx, domain.Decision{Ref: a.Ref, Kind: kind, Amount: a.Amount, Verdict: v, Reason: reason}, true)
}

func ptr[T any](v T) *T { return &v }
