package adapters

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/rails/internal/domain"
)

// Simulator plays the outside world for rails that decide later: what a
// card network or correspondent bank would send by webhook. Real rails
// replace it with their own inbound handlers.
type Simulator struct {
	store Store
	rails map[string]bool // rail name → can bounce
}

func NewSimulator(s Store, canBounce map[string]bool) *Simulator {
	return &Simulator{store: s, rails: canBounce}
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
