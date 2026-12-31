// Package adapter implements payments' api over its application layer; it is
// the only place domain and api types are mapped.
package adapter

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/api"
	"github.com/irfanali17899/fintech/payments/internal/application"
	"github.com/irfanali17899/fintech/payments/internal/domain"
)

type Payments struct{ svc *application.Service }

var _ api.Payments = (*Payments)(nil)

func NewPayments(svc *application.Service) *Payments { return &Payments{svc: svc} }

func (p *Payments) Create(ctx context.Context, cmd api.Create) (api.Payment, error) {
	i, replayed, err := p.svc.Create(ctx, domain.Intent{
		IdempotencyKey: cmd.IdempotencyKey, Rail: cmd.Rail, Kind: cmd.Kind, Amount: cmd.Amount,
		DebitAccount: cmd.DebitAccount, CreditAccount: cmd.CreditAccount,
	})
	if err != nil {
		return api.Payment{}, err
	}
	out := payment(i)
	out.Replayed = replayed
	return out, nil
}

func (p *Payments) Refund(ctx context.Context, cmd api.Refund) (api.Payment, error) {
	i, replayed, err := p.svc.Refund(ctx, cmd.IdempotencyKey, cmd.PaymentID, cmd.Amount)
	if err != nil {
		return api.Payment{}, err
	}
	out := payment(i)
	out.Replayed = replayed
	return out, nil
}

func (p *Payments) Cancel(ctx context.Context, id uuid.UUID) (api.Payment, error) {
	i, err := p.svc.Cancel(ctx, id)
	if err != nil {
		return api.Payment{}, err
	}
	return payment(i), nil
}

func (p *Payments) Get(ctx context.Context, id uuid.UUID) (api.Payment, error) {
	i, err := p.svc.Get(ctx, id)
	if err != nil {
		return api.Payment{}, err
	}
	return payment(i), nil
}

func payment(i *domain.Intent) api.Payment {
	return api.Payment{
		ID: i.ID, Rail: i.Rail, Kind: i.Kind, Amount: i.Amount, Currency: i.Currency,
		DebitAccount: i.DebitAccount, CreditAccount: i.CreditAccount, ParentID: i.ParentIntentID,
		Status: string(i.Status), Reason: i.Reason, LedgerTransactionID: i.LedgerTransactionID,
		CreatedAt: i.CreatedAt,
	}
}
