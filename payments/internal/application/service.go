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
	if _, ok := s.rails.Get(i.Rail); !ok {
		return nil, false, domain.ErrUnknownRail(i.Rail)
	}
	i.RequestHash = i.Hash()
	acc, err := s.ledger.GetAccount(ctx, i.DebitAccount)
	if err != nil {
		return nil, false, err
	}
	i.Currency = acc.Currency

	got, created, err := s.intents.Create(ctx, i)
	if err != nil {
		return nil, false, err
	}
	if got.RequestHash != i.RequestHash {
		return nil, false, domain.ErrKeyReused(i.IdempotencyKey)
	}
	if got.Status == domain.StatusRequested {
		if err := s.placeHold(ctx, got); err != nil {
			return nil, false, err
		}
		if got, err = s.intents.Get(ctx, got.ID); err != nil {
			return nil, false, err
		}
	}
	return got, !created, nil
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*domain.Intent, error) {
	return s.intents.Get(ctx, id)
}

// placeHold asks the ledger for a managed hold under the intent's own key, so
// asking again after a crash finds the same hold, then records it with the
// rail command. A refusal (no funds, a currency mismatch) fails the intent;
// anything else is left for a retry.
func (s *Service) placeHold(ctx context.Context, i *domain.Intent) error {
	res, err := s.ledger.Post(ledgerapi.AsModule(ctx, Module), ledgerapi.PostTransaction{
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
	var refused *errdefs.Error
	if errors.As(err, &refused) && refused.Category != errdefs.Internal {
		return s.intents.Finish(ctx, i.ID, domain.StatusFailed, refused.Code)
	}
	if err != nil {
		return err
	}
	return s.intents.PlaceHold(ctx, i.ID, res.Transaction.ID, domain.RailCommand{
		Command: domain.CommandInitiate, Rail: i.Rail, IntentID: i.ID, Amount: i.Amount, Currency: i.Currency, Kind: i.Kind,
	})
}
