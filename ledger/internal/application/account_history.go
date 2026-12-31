package application

import (
	"context"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
)

const (
	historyDefaultLimit = 50
	historyMaxLimit     = 100
)

type History struct {
	Entries    []domain.AccountEntry
	NextBefore int64 // 0 when there is no further page
}

// History returns an account's statement newest first, cursor-paginated on
// entry seq, optionally narrowed by kind and by effective date.
func (s *Service) History(ctx context.Context, accountID uuid.UUID, f domain.HistoryFilter) (*History, error) {
	if f.From != nil && f.To != nil && !f.From.Before(*f.To) {
		return nil, domain.ErrInvalidDateRange()
	}
	if _, err := s.stores.Accounts.GetByID(ctx, accountID); err != nil {
		return nil, err
	}
	if f.Limit <= 0 {
		f.Limit = historyDefaultLimit
	}
	if f.Limit > historyMaxLimit {
		f.Limit = historyMaxLimit
	}
	// one more than asked: a next page exists only if it has something on it
	page := f.Limit
	f.Limit++
	entries, err := s.stores.Entries.ListByAccount(ctx, accountID, f)
	if err != nil {
		return nil, err
	}
	h := &History{Entries: entries}
	if len(entries) > page {
		h.Entries = entries[:page]
		h.NextBefore = h.Entries[page-1].Seq
	}
	return h, nil
}
