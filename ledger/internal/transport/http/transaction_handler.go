package transporthttp

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/ledger/codes"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/platform/httpx"
)

type TransactionHandler struct {
	ledger api.Ledger
}

func NewTransactionHandler(ledger api.Ledger) *TransactionHandler {
	return &TransactionHandler{ledger}
}

func (h *TransactionHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /transactions/{id}", h.GetTransaction)
	mux.HandleFunc("POST /transactions", h.CreateTransaction)
	mux.HandleFunc("POST /transactions/{id}/reverse", h.ReverseTransaction)
	mux.HandleFunc("POST /transactions/{id}/capture", h.CaptureTransaction)
	mux.HandleFunc("POST /transactions/{id}/void", h.VoidTransaction)
}

func (h *TransactionHandler) GetTransaction(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "id")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	txn, err := h.ledger.GetTransaction(r.Context(), id)
	httpx.OK(w, toTransactionResponse(txn), err)
}

func (h *TransactionHandler) CreateTransaction(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.Decode[createTransactionRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}

	res, err := h.ledger.Post(r.Context(), req.toCommand())
	respondWrite(w, res, err, http.StatusCreated)
}

func (h *TransactionHandler) ReverseTransaction(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "id")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}

	req, err := httpx.Decode[reverseTransactionRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	res, err := h.ledger.Reverse(r.Context(), req.toCommand(id))
	respondRailWrite(w, r, res, err, http.StatusCreated)
}

func (h *TransactionHandler) CaptureTransaction(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "id")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	req, err := httpx.Decode[captureTransactionRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	res, err := h.ledger.Capture(r.Context(), req.toCommand(id))
	respondWrite(w, res, err, http.StatusCreated)
}

func (h *TransactionHandler) VoidTransaction(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "id")
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	req, err := httpx.Decode[voidTransactionRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	res, err := h.ledger.Void(r.Context(), req.toCommand(id))
	respondRailWrite(w, r, res, err, http.StatusOK)
}

// acceptedResponse is a write the ledger committed whose rail call then
// failed: the refund or void exists, and the rail is retried or reconciled.
type acceptedResponse struct {
	transactionResponse
	RailError errorBody `json:"rail_error"`
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// respondRailWrite answers a reverse or void. When the ledger committed but
// the rail call failed, the caller gets 202 with the transaction it now has
// and the rail's error, not a bare 500 that hides it. Every other error,
// including 409 HOLD_ALREADY_SETTLING, is written as usual.
func respondRailWrite(w http.ResponseWriter, r *http.Request, res api.Result, err error, fresh int) {
	var e *errdefs.Error
	if err != nil && res.Transaction.ID != uuid.Nil && errors.As(err, &e) && e.Code == codes.RailFailed {
		slog.WarnContext(r.Context(), "committed; rail call failed", "transaction_id", res.Transaction.ID, "error", e.Cause)
		httpx.WriteJSON(w, http.StatusAccepted, acceptedResponse{
			transactionResponse: toTransactionResponse(res.Transaction),
			RailError:           errorBody{Code: e.Code, Message: e.Message},
		})
		return
	}
	respondWrite(w, res, err, fresh)
}

// respondWrite answers a write: fresh for a new transaction, 200 for a
// replay of one already made.
func respondWrite(w http.ResponseWriter, res api.Result, err error, fresh int) {
	if res.Replayed {
		fresh = http.StatusOK
	}
	httpx.Respond(w, fresh, toTransactionResponse(res.Transaction), err)
}
