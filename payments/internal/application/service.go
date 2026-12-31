// Package application runs payments' use cases: record the intent, place the
// hold through the ledger's api, queue the rail command.
package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	ledgerapi "github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/payments/internal/persistence"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/platform/errdefs"
)

// Module is the name payments calls the ledger as; the holds it places are
// managed by it.
const Module = "payments"

type Service struct {
	intents  *persistence.IntentRepo
	commands *persistence.RailCommandRepo
	ledger   ledgerapi.Ledger
	rails    ports.RailRegistry
	tel      *telemetry
}

func NewService(intents *persistence.IntentRepo, commands *persistence.RailCommandRepo, ledger ledgerapi.Ledger, rails ports.RailRegistry) *Service {
	return &Service{intents: intents, commands: commands, ledger: ledger, rails: rails, tel: newTelemetry(rails)}
}

// Close releases what the service registered globally: the backlog gauges'
// callback, which would otherwise keep polling a closed database.
func (s *Service) Close() error { return s.tel.unregister() }

func (s *Service) Now(ctx context.Context) (time.Time, error) { return s.commands.Now(ctx) }

// Create records the intent first, in its own transaction, then places its
// hold. A retry with the same key finds the intent and finishes whatever a
// crash left undone; the bool is true when the key had been used before.
func (s *Service) Create(ctx context.Context, i domain.Intent) (*domain.Intent, bool, error) {
	if err := i.Validate(); err != nil {
		return nil, false, err
	}
	if i.Kind == domain.KindRefund {
		return nil, false, domain.ErrKindReserved(i.Kind)
	}
	if _, ok := s.rails.Get(i.Rail); !ok {
		return nil, false, domain.ErrUnknownRail(i.Rail)
	}
	i.RequestHash = i.Hash()
	acc, err := s.ledger.GetAccount(ctx, i.DebitAccount)
	if err != nil {
		return nil, false, err
	}
	i.Currency = acc.Currency
	return s.record(ctx, i)
}

// Refund sends amount of a settled payment back across its rail, as an
// intent of its own: a pending reversal in the ledger, then the refund
// command. The rail's answer settles or voids the reversal. The ledger keeps
// the total of every refund within what was paid.
func (s *Service) Refund(ctx context.Context, key string, paymentID uuid.UUID, amount int64) (*domain.Intent, bool, error) {
	parent, err := s.intents.Get(ctx, paymentID)
	if err != nil {
		return nil, false, err
	}
	i := domain.Intent{
		IdempotencyKey: key, Rail: parent.Rail, Kind: domain.KindRefund, Amount: amount, Currency: parent.Currency,
		DebitAccount: parent.CreditAccount, CreditAccount: parent.DebitAccount, ParentIntentID: &parent.ID,
	}
	if err := i.Validate(); err != nil {
		return nil, false, err
	}
	switch {
	case parent.IsRefund():
		return nil, false, domain.ErrNotRefundable(parent.ID)
	case parent.Status != domain.StatusSettled:
		return nil, false, domain.ErrNotSettled(parent.ID, parent.Status)
	}
	if rail, ok := s.rails.Get(parent.Rail); !ok || !rail.Properties().Reversible {
		return nil, false, domain.ErrRailNotReversible(parent.Rail)
	}
	i.RequestHash = i.Hash()
	return s.record(ctx, i)
}

// Cancel asks the rail to withdraw a payment it has not decided yet. The
// payment stays processing until the rail answers: cancelled (the hold is
// voided) or, if it had already decided, that decision. Asking again changes
// nothing.
func (s *Service) Cancel(ctx context.Context, id uuid.UUID) (*domain.Intent, error) {
	i, err := s.intents.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if i.Status == domain.StatusCancelled {
		return i, nil
	}
	if i.IsRefund() || i.Status != domain.StatusProcessing {
		return nil, domain.ErrNotCancellable(i.ID, i.Status)
	}
	if rail, ok := s.rails.Get(i.Rail); !ok || !rail.Properties().CanCancel {
		return nil, domain.ErrRailCannotCancel(i.Rail)
	}
	if err := s.intents.RequestCancel(ctx, i); err != nil {
		return nil, err
	}
	return i, nil
}

// record stores the intent under its key, then places its ledger side unless
// that is done already. A retry with the same key finds the intent and
// finishes whatever a crash left undone; the bool is true when the key had
// been used before.
func (s *Service) record(ctx context.Context, i domain.Intent) (*domain.Intent, bool, error) {
	got, created, err := s.intents.Create(ctx, i)
	if err != nil {
		return nil, false, err
	}
	if got.RequestHash != i.RequestHash {
		return nil, false, domain.ErrKeyReused(i.IdempotencyKey)
	}
	if got, err = s.finishPlacing(ctx, got); err != nil {
		return nil, false, err
	}
	return got, !created, nil
}

func (s *Service) finishPlacing(ctx context.Context, i *domain.Intent) (*domain.Intent, error) {
	if i.Status != domain.StatusRequested {
		return i, nil
	}
	if err := s.place(ctx, i); err != nil {
		return nil, err
	}
	return s.intents.Get(ctx, i.ID)
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*domain.Intent, error) {
	return s.intents.Get(ctx, id)
}

// place asks the ledger for the intent's managed pending transaction under
// the intent's own key, so asking again after a crash finds the same one,
// then records it with the rail command. A payment is a hold; a refund a
// pending reversal of the payment it sends back. A refusal (no funds, more
// than is left to refund) fails the intent; anything else is left for a retry.
func (s *Service) place(ctx context.Context, i *domain.Intent) error {
	pay := ledgerapi.AsModule(ctx, Module)
	cmd := domain.RailCommand{Command: domain.CommandInitiate, Rail: i.Rail, IntentID: i.ID, Amount: i.Amount, Currency: i.Currency, Kind: i.Kind}
	var (
		res ledgerapi.Result
		err error
	)
	if i.IsRefund() {
		parent, perr := s.intents.Get(ctx, *i.ParentIntentID)
		if perr != nil {
			return perr
		}
		res, err = s.ledger.Reverse(pay, ledgerapi.Reverse{
			IdempotencyKey: i.LedgerKey(), TransactionID: *parent.LedgerTransactionID,
			Kind: domain.KindRefund, Amount: i.Amount, Pending: true,
		})
		cmd = domain.RailCommand{Command: domain.CommandRefund, Rail: i.Rail, IntentID: i.ID, OriginalIntentID: &parent.ID, Amount: i.Amount}
	} else {
		res, err = s.ledger.Post(pay, ledgerapi.PostTransaction{
			IdempotencyKey: i.LedgerKey(),
			Kind:           i.Kind,
			Status:         "pending",
			Managed:        true,
			Entries: []ledgerapi.EntryInput{
				{AccountID: i.DebitAccount, Amount: i.Amount, Direction: "debit"},
				{AccountID: i.CreditAccount, Amount: i.Amount, Direction: "credit"},
			},
			Metadata: map[string]string{"payment_id": i.ID.String()},
		})
	}
	var refused *errdefs.Error
	if errors.As(err, &refused) && refused.Category != errdefs.Internal {
		return s.intents.Finish(ctx, i.ID, domain.StatusFailed, refused.Code)
	}
	if err != nil {
		return err
	}
	return s.intents.PlaceHold(ctx, i.ID, res.Transaction.ID, cmd)
}
