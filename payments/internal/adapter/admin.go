package adapter

import (
	"context"

	"github.com/irfanali17899/fintech/payments/api"
	"github.com/irfanali17899/fintech/payments/internal/application"
)

type Admin struct{ svc *application.Service }

var _ api.PaymentsAdmin = (*Admin)(nil)

func NewAdmin(svc *application.Service) *Admin { return &Admin{svc: svc} }

func (a *Admin) Reconcile(ctx context.Context) (api.ReconciliationReport, error) {
	now, err := a.svc.Now(ctx)
	if err != nil {
		return api.ReconciliationReport{}, err
	}
	rep, err := a.svc.Reconcile(ctx, now, 500)
	if err != nil {
		return api.ReconciliationReport{}, err
	}
	out := api.ReconciliationReport{At: rep.At, LedgerChecked: rep.LedgerChecked, AttemptsChecked: rep.AttemptsChecked,
		Findings: make([]api.Finding, len(rep.Findings))}
	for i, f := range rep.Findings {
		out.Findings[i] = api.Finding{Kind: string(f.Kind), Reason: f.Reason, Rail: f.Rail, PaymentID: f.PaymentID,
			LedgerTransactionID: f.LedgerTransactionID, Detail: f.Detail}
	}
	return out, nil
}
