// Package transporthttp serves payments over HTTP. It reaches payments only
// through its api, like any other caller.
package transporthttp

import (
	"net/http"

	"github.com/irfanali17899/fintech/payments/api"
	"github.com/irfanali17899/fintech/platform/httpx"
)

type Handler struct{ payments api.Payments }

func NewHandler(payments api.Payments) *Handler { return &Handler{payments: payments} }

func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /payments", h.Create)
	mux.HandleFunc("GET /payments/{id}", h.Get)
	mux.HandleFunc("POST /payments/{id}/refunds", h.Refund)
	mux.HandleFunc("POST /payments/{id}/cancel", h.Cancel)
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.Decode[createPaymentRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, err := h.payments.Create(r.Context(), req.toCommand())
	respondWrite(w, p, err)
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "id")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, err := h.payments.Get(r.Context(), id)
	httpx.OK(w, toPaymentResponse(p), err)
}

func (h *Handler) Refund(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "id")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	req, err := httpx.Decode[refundRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, err := h.payments.Refund(r.Context(), api.Refund{IdempotencyKey: req.IdempotencyKey, PaymentID: id, Amount: req.Amount})
	respondWrite(w, p, err)
}

// Cancel answers 202: the rail decides whether the payment ends cancelled.
func (h *Handler) Cancel(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "id")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, err := h.payments.Cancel(r.Context(), id)
	httpx.Respond(w, http.StatusAccepted, toPaymentResponse(p), err)
}

// respondWrite answers 201 for a new payment and 200 for a replayed key.
func respondWrite(w http.ResponseWriter, p api.Payment, err error) {
	status := http.StatusCreated
	if p.Replayed {
		status = http.StatusOK
	}
	httpx.Respond(w, status, toPaymentResponse(p), err)
}

type AdminHandler struct{ admin api.PaymentsAdmin }

func NewAdminHandler(admin api.PaymentsAdmin) *AdminHandler { return &AdminHandler{admin: admin} }

func (h *AdminHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/payments/reconciliation", h.Reconcile)
}

func (h *AdminHandler) Reconcile(w http.ResponseWriter, r *http.Request) {
	rep, err := h.admin.Reconcile(r.Context())
	httpx.OK(w, toReconciliationResponse(rep), err)
}
