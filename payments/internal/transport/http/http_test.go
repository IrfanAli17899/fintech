package transporthttp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/payments/api"
	"github.com/irfanali17899/fintech/payments/codes"
	transporthttp "github.com/irfanali17899/fintech/payments/internal/transport/http"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

// fakePayments answers with whatever the test set and records the last command.
type fakePayments struct {
	payment   api.Payment
	err       error
	create    api.Create
	refund    api.Refund
	cancelled uuid.UUID
}

func (f *fakePayments) Create(_ context.Context, cmd api.Create) (api.Payment, error) {
	f.create = cmd
	return f.payment, f.err
}

func (f *fakePayments) Refund(_ context.Context, cmd api.Refund) (api.Payment, error) {
	f.refund = cmd
	return f.payment, f.err
}

func (f *fakePayments) Cancel(_ context.Context, id uuid.UUID) (api.Payment, error) {
	f.cancelled = id
	return f.payment, f.err
}

func (f *fakePayments) Get(context.Context, uuid.UUID) (api.Payment, error) { return f.payment, f.err }

type fakeAdmin struct{ report api.ReconciliationReport }

func (f *fakeAdmin) Reconcile(context.Context) (api.ReconciliationReport, error) {
	return f.report, nil
}

func serve(p api.Payments, a api.PaymentsAdmin) *http.ServeMux {
	mux := http.NewServeMux()
	transporthttp.NewHandler(p).RegisterRoutes(mux)
	transporthttp.NewAdminHandler(a).RegisterRoutes(mux)
	return mux
}

func do(t *testing.T, mux *http.ServeMux, method, path, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %d %q", method, path, rec.Code, rec.Body.String())
	}
	return rec.Code, out
}

func TestCreate_MapsTheRequestAndAnswers201ThenReplays200(t *testing.T) {
	debit, credit, id := uuid.New(), uuid.New(), uuid.New()
	f := &fakePayments{payment: api.Payment{ID: id, Rail: "card", Kind: "topup", Amount: 500, Currency: "PKR", Status: "processing"}}
	mux := serve(f, &fakeAdmin{})
	body := `{"idempotency_key":"k1","rail":"card","kind":"topup","amount":500,"debit_account_id":"` + debit.String() + `","credit_account_id":"` + credit.String() + `"}`

	code, got := do(t, mux, "POST", "/payments", body)
	if code != http.StatusCreated || got["id"] != id.String() || got["status"] != "processing" || got["currency"] != "PKR" {
		t.Fatalf("%d %v", code, got)
	}
	if _, ok := got["parent_id"]; ok {
		t.Fatalf("a payment that is not a refund has no parent_id: %v", got)
	}
	want := api.Create{IdempotencyKey: "k1", Rail: "card", Kind: "topup", Amount: 500, DebitAccount: debit, CreditAccount: credit}
	if f.create != want {
		t.Fatalf("command: %+v", f.create)
	}

	f.payment.Replayed = true
	if code, _ := do(t, mux, "POST", "/payments", body); code != http.StatusOK {
		t.Fatalf("replay: %d", code)
	}
}

func TestCreate_UnknownFieldIsRefused(t *testing.T) {
	f := &fakePayments{}
	code, got := do(t, serve(f, &fakeAdmin{}), "POST", "/payments", `{"idempotency_key":"k","rail":"card","amout":5}`)
	if code != http.StatusBadRequest || got["code"] != "UNKNOWN_FIELD" || f.create != (api.Create{}) {
		t.Fatalf("%d %v", code, got)
	}
}

func TestRefund_TakesThePaymentFromThePath(t *testing.T) {
	paid, refund := uuid.New(), uuid.New()
	f := &fakePayments{payment: api.Payment{ID: refund, Kind: "refund", ParentID: &paid, Status: "processing"}}
	code, got := do(t, serve(f, &fakeAdmin{}), "POST", "/payments/"+paid.String()+"/refunds", `{"idempotency_key":"r1","amount":200}`)
	if code != http.StatusCreated || got["parent_id"] != paid.String() {
		t.Fatalf("%d %v", code, got)
	}
	if f.refund != (api.Refund{IdempotencyKey: "r1", PaymentID: paid, Amount: 200}) {
		t.Fatalf("command: %+v", f.refund)
	}
}

func TestCancel_AnswersAcceptedTheRailDecides(t *testing.T) {
	id := uuid.New()
	f := &fakePayments{payment: api.Payment{ID: id, Status: "processing"}}
	code, got := do(t, serve(f, &fakeAdmin{}), "POST", "/payments/"+id.String()+"/cancel", "")
	if code != http.StatusAccepted || got["status"] != "processing" || f.cancelled != id {
		t.Fatalf("%d %v", code, got)
	}
}

func TestErrors_CarryTheirCode(t *testing.T) {
	mux := serve(&fakePayments{err: errdefs.NotFoundf(codes.PaymentNotFound, "no such payment")}, &fakeAdmin{})
	if code, got := do(t, mux, "GET", "/payments/"+uuid.NewString(), ""); code != http.StatusNotFound || got["code"] != codes.PaymentNotFound {
		t.Fatalf("%d %v", code, got)
	}
	if code, got := do(t, mux, "GET", "/payments/nope", ""); code != http.StatusBadRequest || got["code"] != "INVALID_ID" {
		t.Fatalf("%d %v", code, got)
	}
}

func TestReconciliation_CountsFindingsByKind(t *testing.T) {
	pay := uuid.New()
	a := &fakeAdmin{report: api.ReconciliationReport{LedgerChecked: 4, AttemptsChecked: 2, Findings: []api.Finding{
		{Kind: "overdue", Rail: "swift", PaymentID: pay, Detail: "processing since ..."},
		{Kind: "ledger_orphan", LedgerTransactionID: uuid.New(), Detail: "no payment"},
	}}}
	code, got := do(t, serve(&fakePayments{}, a), "GET", "/admin/payments/reconciliation", "")
	counts, _ := got["counts"].(map[string]any)
	findings, _ := got["findings"].([]any)
	if code != http.StatusOK || got["clean"] != false || counts["overdue"] != 1.0 || got["ledger_transactions_checked"] != 4.0 || len(findings) != 2 {
		t.Fatalf("%d %v", code, got)
	}
	if orphan := findings[1].(map[string]any); orphan["payment_id"] != nil || orphan["ledger_transaction_id"] == nil {
		t.Fatalf("a finding with no payment leaves payment_id out: %v", orphan)
	}
}
