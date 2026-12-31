package transporthttp

import (
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/api"
)

type createPaymentRequest struct {
	IdempotencyKey  string    `json:"idempotency_key"`
	Rail            string    `json:"rail"`
	Kind            string    `json:"kind"`
	Amount          int64     `json:"amount"`
	DebitAccountID  uuid.UUID `json:"debit_account_id"`
	CreditAccountID uuid.UUID `json:"credit_account_id"`
}

func (r createPaymentRequest) toCommand() api.Create {
	return api.Create{IdempotencyKey: r.IdempotencyKey, Rail: r.Rail, Kind: r.Kind, Amount: r.Amount,
		DebitAccount: r.DebitAccountID, CreditAccount: r.CreditAccountID}
}

type refundRequest struct {
	IdempotencyKey string `json:"idempotency_key"`
	Amount         int64  `json:"amount"`
}

type paymentResponse struct {
	ID                  uuid.UUID  `json:"id"`
	Rail                string     `json:"rail"`
	Kind                string     `json:"kind"`
	Amount              int64      `json:"amount"`
	Currency            string     `json:"currency"`
	DebitAccountID      uuid.UUID  `json:"debit_account_id"`
	CreditAccountID     uuid.UUID  `json:"credit_account_id"`
	ParentID            *uuid.UUID `json:"parent_id,omitempty"`
	Status              string     `json:"status"`
	Reason              string     `json:"reason,omitempty"`
	LedgerTransactionID *uuid.UUID `json:"ledger_transaction_id,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
}

func toPaymentResponse(p api.Payment) paymentResponse {
	return paymentResponse{ID: p.ID, Rail: p.Rail, Kind: p.Kind, Amount: p.Amount, Currency: p.Currency,
		DebitAccountID: p.DebitAccount, CreditAccountID: p.CreditAccount, ParentID: p.ParentID, Status: p.Status,
		Reason: p.Reason, LedgerTransactionID: p.LedgerTransactionID, CreatedAt: p.CreatedAt}
}

type findingResponse struct {
	Kind                string     `json:"kind"`
	Reason              string     `json:"reason,omitempty"`
	Rail                string     `json:"rail,omitempty"`
	PaymentID           *uuid.UUID `json:"payment_id,omitempty"`
	LedgerTransactionID *uuid.UUID `json:"ledger_transaction_id,omitempty"`
	Detail              string     `json:"detail"`
}

type reconciliationResponse struct {
	At              time.Time         `json:"at"`
	Clean           bool              `json:"clean"`
	LedgerChecked   int               `json:"ledger_transactions_checked"`
	AttemptsChecked int               `json:"attempts_checked"`
	Counts          map[string]int    `json:"counts"`
	Findings        []findingResponse `json:"findings"`
}

func toReconciliationResponse(r api.ReconciliationReport) reconciliationResponse {
	out := reconciliationResponse{At: r.At, Clean: len(r.Findings) == 0, LedgerChecked: r.LedgerChecked,
		AttemptsChecked: r.AttemptsChecked, Counts: map[string]int{}, Findings: make([]findingResponse, len(r.Findings))}
	for i, f := range r.Findings {
		out.Counts[f.Kind]++
		out.Findings[i] = findingResponse{Kind: f.Kind, Reason: f.Reason, Rail: f.Rail,
			PaymentID: idOrNil(f.PaymentID), LedgerTransactionID: idOrNil(f.LedgerTransactionID), Detail: f.Detail}
	}
	return out
}

func idOrNil(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
