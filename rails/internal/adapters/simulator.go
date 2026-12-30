package adapters

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/rails/internal/domain"
	"github.com/irfanali17899/fintech/rails/internal/persistence"
)

// Simulator plays the outside world for rails that decide later: what a
// card network or correspondent bank would send by webhook. Real rails
// replace it with their own inbound handlers.
type Simulator struct {
	store      Store
	statements *persistence.StatementRepo
	rails      map[string]bool // rail name → can bounce
}

func NewSimulator(s Store, statements *persistence.StatementRepo, canBounce map[string]bool) *Simulator {
	return &Simulator{store: s, statements: statements, rails: canBounce}
}

// Statement imports the bank's statement for a rail: every settled decision
// not reported yet. Returns how many lines it added.
func (s *Simulator) Statement(ctx context.Context, rail string) (int64, error) {
	if _, ok := s.rails[rail]; !ok {
		return 0, domain.ErrUnknownRail
	}
	return s.statements.Generate(ctx, rail)
}

// AddStatementLine imports one line as the bank sent it, to stage a
// difference between the bank and the rail.
func (s *Simulator) AddStatementLine(ctx context.Context, l domain.StatementLine) error {
	if _, ok := s.rails[l.Rail]; !ok {
		return domain.ErrUnknownRail
	}
	return s.statements.Add(ctx, l)
}

// Settle decides that a transfer settled. Idempotent once settled.
func (s *Simulator) Settle(ctx context.Context, transactionID uuid.UUID) error {
	return s.store.locked(ctx, transactionID, func(a *domain.Attempt, r txRepos) error {
		return r.decideFate(ctx, a, domain.KindSettle, domain.VerdictSettled, nil)
	})
}

// Bounce decides that a transfer failed before settlement, on rails that
// can bounce. Idempotent once bounced.
func (s *Simulator) Bounce(ctx context.Context, transactionID uuid.UUID, reason string) error {
	return s.store.locked(ctx, transactionID, func(a *domain.Attempt, r txRepos) error {
		if !s.rails[a.Rail] {
			return domain.ErrCannotBounce
		}
		return r.decideFate(ctx, a, domain.KindSettle, domain.VerdictBounced, &reason)
	})
}
