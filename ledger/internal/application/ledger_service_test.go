package application_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/irfanali17899/fintech/ledger/codes"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger"
	"github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/ledger/internal/adapter"
	"github.com/irfanali17899/fintech/ledger/internal/application"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/internal/persistence"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/errdefs"
	"github.com/irfanali17899/fintech/rails"
)

// product vocabulary used by these tests; the ledger itself has no opinion
const (
	kindTopup    domain.TransactionKind = "topup"
	kindTransfer domain.TransactionKind = "transfer"
	kindPayment  domain.TransactionKind = "payment"
	kindRefund   domain.TransactionKind = "refund"
)

// ---- fixture ----

type fixture struct {
	ctx context.Context
	svc *application.Service
	db  *database.DB
}

func setup(t *testing.T) fixture {
	t.Helper()
	db := connectTestDB(t)
	stores := persistence.NewStores(db)
	return fixture{
		db:  db,
		ctx: context.Background(),
		svc: application.NewService(persistence.NewUnitOfWork(db, stores), stores, application.DefaultPolicy),
	}
}

var migrateOnce sync.Once

// connectTestDB connects and brings both schemas up to date once per run, so a
// stale local database fails here, loudly, rather than in a vague query.
func connectTestDB(t *testing.T) *database.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://fintech:fintech@localhost:5432/fintech_test?sslmode=disable"
	}
	db, err := database.Connect(context.Background(), dsn)
	if err != nil {
		t.Skipf("test database not available (make test-db): %v", err)
	}
	t.Cleanup(func() { db.Close() })
	var merr error
	migrateOnce.Do(func() {
		ctx := context.Background()
		if merr = ledger.Migrate(ctx, db.DB, dsn); merr == nil {
			merr = rails.Migrate(ctx, db.DB, dsn)
		}
	})
	if merr != nil {
		t.Fatalf("migrate: %v", merr)
	}
	return db
}

func must(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	var e *errdefs.Error
	if errors.As(err, &e) && e.Cause != nil {
		t.Fatalf("%v: %v", err, e.Cause)
	}
	t.Fatal(err)
}

func (f fixture) account(t *testing.T, typ domain.AccountType) uuid.UUID {
	t.Helper()
	acc, err := f.svc.CreateAccount(f.ctx, domain.Account{
		OwnerType: domain.OwnerCustomer, OwnerID: uuid.NewString(), Currency: "PKR", Type: typ,
	})
	must(t, err)
	return acc.ID
}

func (f fixture) balance(t *testing.T, id uuid.UUID) domain.Balance {
	t.Helper()
	b, err := f.svc.GetAccountBalance(f.ctx, id)
	must(t, err)
	return *b
}

func (f fixture) post(t *testing.T, tr domain.Transaction) *domain.Transaction {
	t.Helper()
	created, _, err := f.svc.Post(f.ctx, tr)
	must(t, err)
	return created
}

func (f fixture) verifyClean(t *testing.T) {
	t.Helper()
	ms, err := f.svc.VerifyBalances(f.ctx)
	must(t, err)
	if len(ms) != 0 {
		t.Fatalf("balance cache drift: %+v", ms)
	}
}

// expireAll expires every hold due at `at`, in batches, so holds earlier runs
// left behind in the shared database cannot crowd out this test's own.
func (f fixture) expireAll(t *testing.T, at time.Time) int {
	t.Helper()
	total := 0
	for {
		n, err := f.svc.ExpireHolds(f.ctx, at, 100)
		must(t, err)
		total += n
		if n < 100 {
			return total
		}
	}
}

func transfer(from, to uuid.UUID, amt int64, key string) domain.Transaction {
	return domain.Transaction{
		Kind:           kindTransfer,
		IdempotencyKey: key,
		Entries: []domain.Entry{
			{AccountID: from, Amount: amt, Direction: domain.EntryDirectionDebit},
			{AccountID: to, Amount: amt, Direction: domain.EntryDirectionCredit},
		},
	}
}

func hold(from, to uuid.UUID, amt int64, key string) domain.Transaction {
	x := transfer(from, to, amt, key)
	x.Kind = kindPayment
	x.Status = domain.TransactionStatusPending
	return x
}

func holdExpiring(from, to uuid.UUID, amt int64, at time.Time) domain.Transaction {
	h := hold(from, to, amt, uuid.NewString())
	h.ExpiresAt = &at
	return h
}

// ---- story 2: posting ----

func TestPost_Success(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)

	got := f.post(t, transfer(cash, ali, 100000, uuid.NewString()))
	if got.Status != domain.TransactionStatusPosted || got.PostedAt == nil {
		t.Fatalf("status=%s posted_at=%v", got.Status, got.PostedAt)
	}
	if len(got.Entries) != 2 {
		t.Fatalf("entries = %d", len(got.Entries))
	}
	back, err := f.svc.GetTransaction(f.ctx, got.ID)
	must(t, err)
	if len(back.Entries) != 2 {
		t.Fatalf("GetTransaction entries = %d", len(back.Entries))
	}
	if b := f.balance(t, ali); b.Posted != 100000 {
		t.Fatalf("ali posted = %d", b.Posted)
	}
	f.verifyClean(t)
}

func TestPost_UnknownAccount(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	_, _, err := f.svc.Post(f.ctx, transfer(cash, uuid.New(), 100, uuid.NewString()))
	if !errdefs.Is(err, codes.AccountNotFound) {
		t.Fatalf("want ACCOUNT_NOT_FOUND, got %v", err)
	}
}

func TestPost_CurrencyMismatch(t *testing.T) {
	f := setup(t)
	pkr := f.account(t, domain.AccountAsset)
	usd, err := f.svc.CreateAccount(f.ctx, domain.Account{
		OwnerType: domain.OwnerCustomer, OwnerID: uuid.NewString(), Currency: "USD", Type: domain.AccountLiability,
	})
	must(t, err)
	_, _, err = f.svc.Post(f.ctx, transfer(pkr, usd.ID, 100, uuid.NewString()))
	if !errdefs.Is(err, codes.CurrencyMismatch) {
		t.Fatalf("want CURRENCY_MISMATCH, got %v", err)
	}
}

// ---- story 7: idempotency ----

func TestPost_ReplayReturnsOriginal(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	key := uuid.NewString()

	first, replayed, err := f.svc.Post(f.ctx, transfer(cash, ali, 100, key))
	must(t, err)
	if replayed {
		t.Fatal("first post marked as replay")
	}
	second, replayed, err := f.svc.Post(f.ctx, transfer(cash, ali, 100, key))
	must(t, err)
	if !replayed || second.ID != first.ID {
		t.Fatalf("replay=%v id match=%v", replayed, second.ID == first.ID)
	}
	if b := f.balance(t, ali); b.Posted != 100 {
		t.Fatalf("replay double-posted: %d", b.Posted)
	}
}

func TestPost_KeyReusedWithDifferentPayload(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	key := uuid.NewString()

	f.post(t, transfer(cash, ali, 100, key))
	_, _, err := f.svc.Post(f.ctx, transfer(cash, ali, 101, key))
	if !errdefs.Is(err, codes.IdempotencyKeyReused) {
		t.Fatalf("want IDEMPOTENCY_KEY_REUSED, got %v", err)
	}
}

func TestPost_ConcurrentSameKeyCreatesOne(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	key := uuid.NewString()

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids = map[uuid.UUID]bool{}
	)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, _, err := f.svc.Post(f.ctx, transfer(cash, ali, 100, key))
			if err != nil {
				t.Errorf("post: %v", err)
				return
			}
			mu.Lock()
			ids[got.ID] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(ids) != 1 {
		t.Fatalf("want 1 transaction, got %d", len(ids))
	}
	if b := f.balance(t, ali); b.Posted != 100 {
		t.Fatalf("ali posted = %d, want 100", b.Posted)
	}
}

// ---- story 8: overdraft ----

func TestPost_InsufficientFunds(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)

	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	_, _, err := f.svc.Post(f.ctx, transfer(ali, sara, 1001, uuid.NewString()))
	if !errdefs.Is(err, codes.InsufficientFunds) {
		t.Fatalf("want INSUFFICIENT_FUNDS, got %v", err)
	}
	if b := f.balance(t, ali); b.Posted != 1000 {
		t.Fatalf("balance changed on rejected transfer: %d", b.Posted)
	}
}

func TestPost_AssetMayGoNegative(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	if b := f.balance(t, cash); b.Posted != 1000 {
		t.Fatalf("cash normal balance = %d, want 1000", b.Posted)
	}
}

func TestPost_ConcurrentTransfersCannotOverdraw(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		ok, bad int
	)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := f.svc.Post(f.ctx, transfer(ali, sara, 100, uuid.NewString()))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errdefs.Is(err, codes.InsufficientFunds):
				bad++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 10 || bad != 10 {
		t.Fatalf("want 10 ok / 10 rejected, got %d / %d", ok, bad)
	}
	if b := f.balance(t, ali); b.Posted != 0 {
		t.Fatalf("ali posted = %d, want 0", b.Posted)
	}
	f.verifyClean(t)
}

func TestPost_OppositeDirectionsDoNotDeadlock(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	a := f.account(t, domain.AccountLiability)
	b := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, a, 10000, uuid.NewString()))
	f.post(t, transfer(cash, b, 10000, uuid.NewString()))

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, _, err := f.svc.Post(f.ctx, transfer(a, b, 10, uuid.NewString())); err != nil {
				t.Errorf("a→b: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, _, err := f.svc.Post(f.ctx, transfer(b, a, 10, uuid.NewString())); err != nil {
				t.Errorf("b→a: %v", err)
			}
		}()
	}
	wg.Wait()
	if total := f.balance(t, a).Posted + f.balance(t, b).Posted; total != 20000 {
		t.Fatalf("money created or destroyed: %d", total)
	}
}

// ---- stories 9–10: reversals ----

func TestReverse_PartialThenRest(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	fees := f.account(t, domain.AccountRevenue)

	f.post(t, transfer(cash, ali, 120, uuid.NewString()))
	pay := f.post(t, domain.Transaction{
		Kind: kindPayment, IdempotencyKey: uuid.NewString(),
		Entries: []domain.Entry{
			{AccountID: ali, Amount: 120, Direction: domain.EntryDirectionDebit},
			{AccountID: shop, Amount: 115, Direction: domain.EntryDirectionCredit},
			{AccountID: fees, Amount: 5, Direction: domain.EntryDirectionCredit},
		},
	})

	r1, _, err := f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: pay.ID, Amount: 50, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if r1.ParentID == nil || *r1.ParentID != pay.ID {
		t.Fatal("reversal not linked to original")
	}
	if b := f.balance(t, shop); b.Posted != 115-48 {
		t.Fatalf("shop after partial = %d, want 67", b.Posted)
	}

	_, _, err = f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: pay.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)

	orig, err := f.svc.GetTransaction(f.ctx, pay.ID)
	must(t, err)
	if orig.Status != domain.TransactionStatusPosted {
		t.Fatalf("original status = %s, want posted (reversal never mutates the original)", orig.Status)
	}
	if b := f.balance(t, ali); b.Posted != 120 {
		t.Fatalf("ali should be whole again, got %d", b.Posted)
	}
	if b := f.balance(t, shop); b.Posted != 0 {
		t.Fatalf("shop should be back to 0, got %d", b.Posted)
	}

	_, _, err = f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: pay.ID, Amount: 1, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.ReversalExceedsOriginal) {
		t.Fatalf("want REVERSAL_EXCEEDS_ORIGINAL, got %v", err)
	}
	f.verifyClean(t)
}

func TestReverse_ExceedsOriginal(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 100, uuid.NewString()))
	pay := f.post(t, transfer(ali, sara, 100, uuid.NewString()))

	_, _, err := f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: pay.ID, Amount: 101, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.ReversalExceedsOriginal) {
		t.Fatalf("want REVERSAL_EXCEEDS_ORIGINAL, got %v", err)
	}
	_, _, err = f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: pay.ID, Amount: 40, IdempotencyKey: uuid.NewString()})
	must(t, err)
	// reversed+amount would wrap past MaxInt64 and look small
	_, _, err = f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: pay.ID, Amount: math.MaxInt64 - 20, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.ReversalExceedsOriginal) {
		t.Fatalf("overflowing amount: want REVERSAL_EXCEEDS_ORIGINAL, got %v", err)
	}
	f.verifyClean(t)
}

func TestReverse_ConcurrentPartialsCannotExceed(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 120, uuid.NewString()))
	pay := f.post(t, transfer(ali, sara, 120, uuid.NewString()))

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		ok, bad int
	)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: pay.ID, Amount: 70, IdempotencyKey: uuid.NewString()})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errdefs.Is(err, codes.ReversalExceedsOriginal):
				bad++
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || bad != 1 {
		t.Fatalf("want exactly one of two 70-reversals against 120, got ok=%d bad=%d", ok, bad)
	}
}

// ---- stories 11–12: holds and available balance ----

func TestPost_PendingDoesNotMoveMoney(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)

	got := f.post(t, func() domain.Transaction {
		x := transfer(cash, ali, 5000, uuid.NewString())
		x.Kind, x.Status = kindTopup, domain.TransactionStatusPending
		return x
	}())
	if got.Status != domain.TransactionStatusPending || got.PostedAt != nil {
		t.Fatalf("status=%s posted_at=%v", got.Status, got.PostedAt)
	}
	b := f.balance(t, ali)
	if b.Posted != 0 || b.PendingIn != 5000 || b.Available != 0 {
		t.Fatalf("ali: %+v", b)
	}
	f.verifyClean(t)
}

func TestPost_HoldReducesAvailable(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)

	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	f.post(t, hold(ali, sara, 500, uuid.NewString()))

	b := f.balance(t, ali)
	if b.Posted != 1000 || b.PendingOut != 500 || b.Available != 500 {
		t.Fatalf("ali after hold: %+v", b)
	}
	s := f.balance(t, sara)
	if s.Posted != 0 || s.PendingIn != 500 || s.Available != 0 {
		t.Fatalf("sara: pending credit must not be available: %+v", s)
	}
}

func TestPost_HoldThenOverdrawRejected(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)

	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	f.post(t, hold(ali, sara, 500, uuid.NewString()))

	_, _, err := f.svc.Post(f.ctx, transfer(ali, sara, 600, uuid.NewString()))
	if !errdefs.Is(err, codes.InsufficientFunds) {
		t.Fatalf("want INSUFFICIENT_FUNDS, got %v", err)
	}
	f.post(t, transfer(ali, sara, 400, uuid.NewString()))
	if b := f.balance(t, ali); b.Available != 100 {
		t.Fatalf("ali available = %d, want 100", b.Available)
	}
}

func TestPost_ConcurrentHoldsCannotOverReserve(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		ok, bad int
	)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := f.svc.Post(f.ctx, hold(ali, sara, 100, uuid.NewString()))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errdefs.Is(err, codes.InsufficientFunds):
				bad++
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 10 || bad != 10 {
		t.Fatalf("want 10/10, got ok=%d bad=%d", ok, bad)
	}
	if b := f.balance(t, ali); b.Available != 0 || b.PendingOut != 1000 {
		t.Fatalf("ali: %+v", b)
	}
	f.verifyClean(t)
}

func TestPost_ConcurrentCreditsToOneMerchant(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	shop := f.account(t, domain.AccountLiability)

	const n = 50
	wallets := make([]uuid.UUID, n)
	for i := range wallets {
		wallets[i] = f.account(t, domain.AccountLiability)
		f.post(t, transfer(cash, wallets[i], 100, uuid.NewString()))
	}

	var wg sync.WaitGroup
	for _, w := range wallets {
		wg.Add(1)
		go func(w uuid.UUID) {
			defer wg.Done()
			if _, _, err := f.svc.Post(f.ctx, transfer(w, shop, 100, uuid.NewString())); err != nil {
				t.Errorf("payment to shop: %v", err)
			}
		}(w)
	}
	wg.Wait()

	if b := f.balance(t, shop); b.Posted != n*100 {
		t.Fatalf("shop posted = %d, want %d", b.Posted, n*100)
	}
	f.verifyClean(t)
}

// ---- story 13: capture and void ----

func TestCapture_Full(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	cap, replayed, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if replayed || cap.Status != domain.TransactionStatusPosted || cap.ParentID == nil || *cap.ParentID != h.ID {
		t.Fatalf("capture: %+v", cap)
	}
	if cap.Kind != h.Kind {
		t.Fatalf("capture kind = %s, want %s", cap.Kind, h.Kind)
	}
	holdNow, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if holdNow.Status != domain.TransactionStatusVoided {
		t.Fatalf("hold status = %s, want voided", holdNow.Status)
	}
	a := f.balance(t, ali)
	if a.Posted != 500 || a.PendingOut != 0 || a.Available != 500 {
		t.Fatalf("ali: %+v", a)
	}
	s := f.balance(t, shop)
	if s.Posted != 500 || s.PendingIn != 0 {
		t.Fatalf("shop: %+v", s)
	}
	f.verifyClean(t)
}

func TestCapture_PartialKeepsRestReserved(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	cap, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if cap.Total() != 300 {
		t.Fatalf("capture total = %d, want 300", cap.Total())
	}

	a := f.balance(t, ali)
	if a.Posted != 700 || a.PendingOut != 200 || a.Available != 500 {
		t.Fatalf("ali: only the captured portion should be released: %+v", a)
	}
	if s := f.balance(t, shop); s.Posted != 300 || s.PendingIn != 200 {
		t.Fatalf("shop: %+v", s)
	}

	holdNow, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if holdNow.Status != domain.TransactionStatusPending {
		t.Fatalf("hold should stay pending after partial capture, got %s", holdNow.Status)
	}
	f.verifyClean(t)
}

func TestCapture_ExceedsHold(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 501, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.CaptureExceedsHold) {
		t.Fatalf("want CAPTURE_EXCEEDS_HOLD, got %v", err)
	}
	if b := f.balance(t, ali); b.PendingOut != 500 {
		t.Fatalf("hold disturbed by rejected capture: %+v", b)
	}
}

func TestCapture_NotPending(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	posted := f.post(t, transfer(ali, shop, 100, uuid.NewString()))

	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: posted.ID, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.TransactionNotPending) {
		t.Fatalf("capture posted: want TRANSACTION_NOT_PENDING, got %v", err)
	}
	_, _, err = f.svc.Void(f.ctx, application.VoidCommand{HoldID: posted.ID, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.TransactionNotPending) {
		t.Fatalf("void posted: want TRANSACTION_NOT_PENDING, got %v", err)
	}
}

func TestVoid_ReleasesHold(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	v, _, err := f.svc.Void(f.ctx, application.VoidCommand{HoldID: h.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if v.ID != h.ID || v.Status != domain.TransactionStatusVoided {
		t.Fatalf("void: %+v", v)
	}
	a := f.balance(t, ali)
	if a.Posted != 1000 || a.PendingOut != 0 || a.Available != 1000 {
		t.Fatalf("ali after void: %+v", a)
	}
	if s := f.balance(t, shop); s.Posted != 0 || s.PendingIn != 0 {
		t.Fatalf("shop after void: %+v", s)
	}
	_, _, err = f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.TransactionNotPending) {
		t.Fatalf("want TRANSACTION_NOT_PENDING, got %v", err)
	}
	f.verifyClean(t)
}

func TestCapture_ReplayReturnsCapture(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))
	key := uuid.NewString()

	first, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: key})
	must(t, err)
	second, replayed, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: key})
	must(t, err)
	if !replayed || second.ID != first.ID {
		t.Fatalf("replay=%v same=%v", replayed, second.ID == first.ID)
	}
	if b := f.balance(t, shop); b.Posted != 300 {
		t.Fatalf("replay double-captured: %d", b.Posted)
	}
}

func TestCapture_ConcurrentCapturesOnlyOneWins(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		ok, bad int
	)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, IdempotencyKey: uuid.NewString()})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errdefs.Is(err, codes.TransactionNotPending):
				bad++
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || bad != 4 {
		t.Fatalf("want 1 capture / 4 rejected, got %d / %d", ok, bad)
	}
	if b := f.balance(t, shop); b.Posted != 500 {
		t.Fatalf("shop posted = %d, want 500", b.Posted)
	}
	f.verifyClean(t)
}

func TestCapture_TwiceThenExhausted(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)
	_, _, err = f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)

	holdNow, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if holdNow.Status != domain.TransactionStatusVoided {
		t.Fatalf("fully captured hold should be voided, got %s", holdNow.Status)
	}
	a := f.balance(t, ali)
	if a.Posted != 500 || a.PendingOut != 0 || a.Available != 500 {
		t.Fatalf("ali: %+v", a)
	}
	if s := f.balance(t, shop); s.Posted != 500 || s.PendingIn != 0 {
		t.Fatalf("shop: %+v", s)
	}
	_, _, err = f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 1, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.TransactionNotPending) {
		t.Fatalf("want TRANSACTION_NOT_PENDING, got %v", err)
	}
	f.verifyClean(t)
}

func TestVoid_AfterPartialReleasesRest(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)
	_, _, err = f.svc.Void(f.ctx, application.VoidCommand{HoldID: h.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)

	a := f.balance(t, ali)
	if a.Posted != 700 || a.PendingOut != 0 || a.Available != 700 {
		t.Fatalf("ali: captured 300 stays, rest released: %+v", a)
	}
	if s := f.balance(t, shop); s.Posted != 300 || s.PendingIn != 0 {
		t.Fatalf("shop: %+v", s)
	}
	f.verifyClean(t)
}

// ---- story 14: expiry ----

func TestExpireHolds_VoidsPastDue(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, holdExpiring(ali, shop, 500, time.Now().Add(-time.Minute)))

	if n := f.expireAll(t, time.Now()); n < 1 {
		t.Fatalf("expired %d, want at least 1", n)
	}
	got, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if got.Status != domain.TransactionStatusVoided {
		t.Fatalf("status = %s, want voided", got.Status)
	}
	if b := f.balance(t, ali); b.PendingOut != 0 || b.Available != 1000 {
		t.Fatalf("reservation not released: %+v", b)
	}
	f.verifyClean(t)
}

func TestCallersCannotTakeTheLedgersOwnKeys(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, holdExpiring(ali, shop, 500, time.Now().Add(-time.Minute)))

	// a caller using the expirer's key gets its own, separate key
	f.post(t, transfer(cash, ali, 1, "expire:"+h.ID.String()))

	f.expireAll(t, time.Now())
	got, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if got.Status != domain.TransactionStatusVoided {
		t.Fatalf("hold must still expire, got %s", got.Status)
	}
	f.verifyClean(t)
}

func TestExpireHolds_OneFailingHoldDoesNotStopTheRest(t *testing.T) {
	f := setup(t)
	f.expireAll(t, time.Now())
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	past := time.Now().Add(-time.Minute)
	bad := f.post(t, holdExpiring(ali, shop, 100, past.Add(-time.Second)))
	good := f.post(t, holdExpiring(ali, shop, 200, past))

	// make the bad hold's void fail: its system key already means something else
	_, err := f.db.ExecContext(f.ctx, `INSERT INTO ledger.idempotency_keys (scope, key, request_hash, resource_type)
		VALUES ('system', $1, 'other', 'transaction')`, "expire:"+bad.ID.String())
	must(t, err)
	t.Cleanup(func() {
		f.db.ExecContext(f.ctx, `DELETE FROM ledger.idempotency_keys WHERE scope = 'system' AND key = $1`, "expire:"+bad.ID.String())
		f.expireAll(t, time.Now().Add(2*time.Hour))
	})

	f.expireAll(t, time.Now())
	status := func(id uuid.UUID) domain.TransactionStatus {
		got, err := f.svc.GetTransaction(f.ctx, id)
		must(t, err)
		return got.Status
	}
	if status(good.ID) != domain.TransactionStatusVoided || status(bad.ID) != domain.TransactionStatusPending {
		t.Fatalf("good %s, bad %s", status(good.ID), status(bad.ID))
	}
	var attempts int
	must(t, f.db.QueryRowContext(f.ctx, `SELECT attempts FROM ledger.hold_expiry_retries WHERE transaction_id = $1`, bad.ID).Scan(&attempts))
	f.expireAll(t, time.Now())
	var again int
	must(t, f.db.QueryRowContext(f.ctx, `SELECT attempts FROM ledger.hold_expiry_retries WHERE transaction_id = $1`, bad.ID).Scan(&again))
	if attempts != 1 || again != 1 {
		t.Fatalf("attempts %d then %d: the failed hold must wait for its retry time", attempts, again)
	}
}

func TestExpireKeys_KeepsTheLedgersOwn(t *testing.T) {
	f := setup(t)
	old, sys := "old-"+uuid.NewString(), "settle:"+uuid.NewString()
	_, err := f.db.ExecContext(f.ctx, `INSERT INTO ledger.idempotency_keys (scope, key, request_hash, resource_type, created_at)
		VALUES ('api', $1, 'h', 'transaction', now() - interval '31 days'),
		       ('system', $2, 'h', 'transaction', now() - interval '31 days')`, old, sys)
	must(t, err)
	for {
		n, err := f.svc.ExpireKeys(f.ctx, 1000)
		must(t, err)
		if n < 1000 {
			break
		}
	}
	var n int
	must(t, f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM ledger.idempotency_keys WHERE key IN ($1, $2)`, old, sys).Scan(&n))
	if n != 1 {
		t.Fatalf("want only the system key left, %d remain", n)
	}
}

func TestExpireHolds_LeavesFutureAlone(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, holdExpiring(ali, shop, 500, time.Now().Add(time.Hour)))

	f.expireAll(t, time.Now())
	got, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if got.Status != domain.TransactionStatusPending {
		t.Fatalf("future hold touched: %s", got.Status)
	}
}

func TestExpireHolds_PartiallyCapturedReleasesRest(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, holdExpiring(ali, shop, 500, time.Now().Add(-time.Minute)))
	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)

	f.expireAll(t, time.Now())
	a := f.balance(t, ali)
	if a.Posted != 700 || a.PendingOut != 0 || a.Available != 700 {
		t.Fatalf("ali: %+v", a)
	}
	f.verifyClean(t)
}

func TestExpireHolds_ConcurrentWorkersVoidEachOnce(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	shop := f.account(t, domain.AccountLiability)
	const n = 20
	ids := make([]uuid.UUID, n)
	for i := range ids {
		w := f.account(t, domain.AccountLiability)
		f.post(t, transfer(cash, w, 100, uuid.NewString()))
		ids[i] = f.post(t, holdExpiring(w, shop, 100, time.Now().Add(-time.Minute))).ID
	}

	var wg sync.WaitGroup
	var total atomic.Int64
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				n, err := f.svc.ExpireHolds(f.ctx, time.Now(), 5)
				if err != nil {
					t.Errorf("expire: %v", err)
					return
				}
				if n == 0 {
					return
				}
				total.Add(int64(n))
			}
		}()
	}
	wg.Wait()

	for _, id := range ids {
		got, err := f.svc.GetTransaction(f.ctx, id)
		must(t, err)
		if got.Status != domain.TransactionStatusVoided {
			t.Fatalf("hold %s not voided", id)
		}
	}
	f.verifyClean(t)
}

// ---- managed transactions ----

func managedHold(t *testing.T, f fixture, l api.Ledger, from, to uuid.UUID, amt int64, expires *time.Time) api.Transaction {
	t.Helper()
	res, err := l.Post(api.AsModule(f.ctx, "payments"), api.PostTransaction{
		IdempotencyKey: uuid.NewString(), Kind: "payment", Status: string(domain.TransactionStatusPending),
		Managed: true, ExpiresAt: expires,
		Entries: []api.EntryInput{
			{AccountID: from, Amount: amt, Direction: string(domain.EntryDirectionDebit)},
			{AccountID: to, Amount: amt, Direction: string(domain.EntryDirectionCredit)},
		},
	})
	must(t, err)
	if res.Transaction.ManagedBy != "payments" {
		t.Fatalf("managed_by = %q, want payments", res.Transaction.ManagedBy)
	}
	return res.Transaction
}

func TestManaged_OnlyItsModuleChangesIt(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	pay := api.AsModule(f.ctx, "payments")
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := managedHold(t, f, l, ali, shop, 500, nil)

	// no caller (the HTTP transport never marks one) and the wrong module
	for name, ctx := range map[string]context.Context{"no caller": f.ctx, "wallet": api.AsModule(f.ctx, "wallet")} {
		_, err := l.Capture(ctx, api.Capture{IdempotencyKey: uuid.NewString(), HoldID: h.ID, Amount: 100})
		if !errdefs.Is(err, codes.TransactionManaged) {
			t.Fatalf("%s capture: want TRANSACTION_MANAGED, got %v", name, err)
		}
		_, err = l.Void(ctx, api.Void{IdempotencyKey: uuid.NewString(), HoldID: h.ID})
		if !errdefs.Is(err, codes.TransactionManaged) {
			t.Fatalf("%s void: want TRANSACTION_MANAGED, got %v", name, err)
		}
		_, err = l.Settle(ctx, api.Settle{IdempotencyKey: uuid.NewString(), TransactionID: h.ID})
		if !errdefs.Is(err, codes.TransactionManaged) {
			t.Fatalf("%s settle: want TRANSACTION_MANAGED, got %v", name, err)
		}
	}

	c, err := l.Capture(pay, api.Capture{IdempotencyKey: uuid.NewString(), HoldID: h.ID, Amount: 100})
	must(t, err)
	if c.Transaction.ManagedBy != "payments" {
		t.Fatalf("capture child managed_by = %q, want payments", c.Transaction.ManagedBy)
	}
	_, err = l.Settle(pay, api.Settle{IdempotencyKey: uuid.NewString(), TransactionID: h.ID})
	if !errdefs.Is(err, codes.HoldPartiallyCaptured) {
		t.Fatalf("settle after capture: want HOLD_PARTIALLY_CAPTURED, got %v", err)
	}
	_, err = l.Void(pay, api.Void{IdempotencyKey: uuid.NewString(), HoldID: h.ID})
	must(t, err)

	// a posted capture is reversed only by its module too
	_, err = l.Reverse(f.ctx, api.Reverse{IdempotencyKey: uuid.NewString(), TransactionID: c.Transaction.ID, Kind: "refund"})
	if !errdefs.Is(err, codes.TransactionManaged) {
		t.Fatalf("reverse: want TRANSACTION_MANAGED, got %v", err)
	}
	r, err := l.Reverse(pay, api.Reverse{IdempotencyKey: uuid.NewString(), TransactionID: c.Transaction.ID, Kind: "refund"})
	must(t, err)
	if r.Transaction.ManagedBy != "payments" {
		t.Fatalf("refund managed_by = %q, want payments", r.Transaction.ManagedBy)
	}
	if b := f.balance(t, ali); b.Posted != 1000 || b.PendingOut != 0 {
		t.Fatalf("ali: %+v", b)
	}
	f.verifyClean(t)
}

func TestManaged_PostNeedsACaller(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	_, err := adapter.NewLedger(f.svc).Post(f.ctx, api.PostTransaction{
		IdempotencyKey: uuid.NewString(), Kind: "topup", Managed: true,
		Entries: []api.EntryInput{
			{AccountID: cash, Amount: 1, Direction: string(domain.EntryDirectionDebit)},
			{AccountID: ali, Amount: 1, Direction: string(domain.EntryDirectionCredit)},
		},
	})
	if !errdefs.Is(err, codes.CallerRequired) {
		t.Fatalf("want CALLER_REQUIRED, got %v", err)
	}
}

func TestManaged_SettlePostsInPlace(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	pay := api.AsModule(f.ctx, "payments")
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := managedHold(t, f, l, ali, shop, 400, nil)

	key := uuid.NewString()
	s, err := l.Settle(pay, api.Settle{IdempotencyKey: key, TransactionID: h.ID})
	must(t, err)
	if s.Transaction.ID != h.ID || s.Transaction.Status != string(domain.TransactionStatusPosted) || s.Transaction.PostedAt == nil {
		t.Fatalf("settle: %+v", s.Transaction)
	}
	again, err := l.Settle(pay, api.Settle{IdempotencyKey: key, TransactionID: h.ID})
	must(t, err)
	if !again.Replayed {
		t.Fatal("settle replay not marked replayed")
	}
	if b := f.balance(t, ali); b.Posted != 600 || b.PendingOut != 0 {
		t.Fatalf("ali: %+v", b)
	}
	if b := f.balance(t, shop); b.Posted != 400 || b.PendingIn != 0 {
		t.Fatalf("shop: %+v", b)
	}
	f.verifyClean(t)
}

func TestManaged_PendingRefundIsReservedUntilClosed(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	pay := api.AsModule(f.ctx, "payments")
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := managedHold(t, f, l, ali, shop, 400, nil)
	_, err := l.Settle(pay, api.Settle{IdempotencyKey: uuid.NewString(), TransactionID: h.ID})
	must(t, err)

	refund := func(amount int64) (api.Result, error) {
		return l.Reverse(pay, api.Reverse{IdempotencyKey: uuid.NewString(), TransactionID: h.ID, Kind: "refund", Amount: amount, Pending: true})
	}
	bounced, err := refund(300)
	must(t, err)
	if bounced.Transaction.Status != string(domain.TransactionStatusPending) || bounced.Transaction.ManagedBy != "payments" {
		t.Fatalf("pending refund: %+v", bounced.Transaction)
	}
	if b := f.balance(t, shop); b.Posted != 400 || b.PendingOut != 300 {
		t.Fatalf("shop while the refund is pending: %+v", b)
	}
	if _, err := refund(200); !errdefs.Is(err, codes.ReversalExceedsOriginal) {
		t.Fatalf("a pending refund must count against what is left: %v", err)
	}
	_, err = l.Void(pay, api.Void{IdempotencyKey: uuid.NewString(), HoldID: bounced.Transaction.ID, Reason: "refund refused"})
	must(t, err)
	settled, err := refund(400)
	must(t, err)
	_, err = l.Settle(pay, api.Settle{IdempotencyKey: uuid.NewString(), TransactionID: settled.Transaction.ID})
	must(t, err)
	if b := f.balance(t, ali); b.Posted != 1000 || b.PendingIn != 0 {
		t.Fatalf("ali after the refund: %+v", b)
	}
	if b := f.balance(t, shop); b.Posted != 0 || b.PendingOut != 0 {
		t.Fatalf("shop after the refund: %+v", b)
	}
	f.verifyClean(t)
}

func TestReverse_PendingNeedsAManagedOriginal(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	posted := f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	_, err := l.Reverse(f.ctx, api.Reverse{IdempotencyKey: uuid.NewString(), TransactionID: posted.ID, Kind: "refund", Pending: true})
	if !errdefs.Is(err, codes.PendingReverseUnmanaged) {
		t.Fatalf("want PENDING_REVERSE_UNMANAGED, got %v", err)
	}
}

func TestExpireHolds_LeavesManagedAlone(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	past := time.Now().Add(-time.Minute)
	h := managedHold(t, f, l, ali, shop, 500, &past)

	f.expireAll(t, time.Now())
	got, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if got.Status != domain.TransactionStatusPending {
		t.Fatalf("managed hold expired by the ledger: %s", got.Status)
	}
}

func TestBackstop_ChildIsManagedLikeItsParent(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := managedHold(t, f, l, ali, shop, 500, nil)

	for _, by := range []any{nil, "wallet"} {
		_, err := f.db.ExecContext(f.ctx, `
			INSERT INTO ledger.transactions (kind, relation, parent_id, managed_by) VALUES ('voids', 'voids', $1, $2)`, h.ID, by)
		if err == nil || !strings.Contains(err.Error(), "managed like its parent") {
			t.Fatalf("close managed by %v: want refusal, got %v", by, err)
		}
	}
}

func TestKeys_EachCallerHasItsOwn(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	post := func(ctx context.Context, key string, amt int64) (api.Result, error) {
		return l.Post(ctx, api.PostTransaction{IdempotencyKey: key, Kind: "topup", Entries: []api.EntryInput{
			{AccountID: cash, Amount: amt, Direction: string(domain.EntryDirectionDebit)},
			{AccountID: ali, Amount: amt, Direction: string(domain.EntryDirectionCredit)},
		}})
	}
	key := uuid.NewString()
	// an HTTP caller takes the key first, for a different request
	squat, err := post(f.ctx, key, 1)
	must(t, err)

	pay := api.AsModule(f.ctx, "payments")
	mine, err := post(pay, key, 100)
	must(t, err)
	if mine.Replayed || mine.Transaction.ID == squat.Transaction.ID {
		t.Fatalf("the module's key was taken by another caller: %+v", mine)
	}
	again, err := post(pay, key, 100)
	must(t, err)
	if !again.Replayed || again.Transaction.ID != mine.Transaction.ID {
		t.Fatalf("the module's own retry did not replay: %+v", again)
	}
	other, err := post(api.AsModule(f.ctx, "wallet"), key, 100)
	must(t, err)
	if other.Replayed || other.Transaction.ID == mine.Transaction.ID {
		t.Fatal("two modules share a key")
	}
	f.verifyClean(t)
}

func TestSummary_SettlementLabels(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 10000, uuid.NewString()))

	label := func(id uuid.UUID) string {
		t.Helper()
		got, err := f.svc.GetTransaction(f.ctx, id)
		must(t, err)
		return got.Summary.Settlement
	}

	full := f.post(t, hold(ali, shop, 400, uuid.NewString()))
	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: full.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if l := label(full.ID); l != "settled_via_children" {
		t.Fatalf("fully captured hold: %s", l)
	}

	partial := f.post(t, hold(ali, shop, 500, uuid.NewString()))
	_, _, err = f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: partial.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)
	_, _, err = f.svc.Void(f.ctx, application.VoidCommand{HoldID: partial.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if l := label(partial.ID); l != "partially_settled" {
		t.Fatalf("partly captured then voided: %s", l)
	}

	cancelled := f.post(t, hold(ali, shop, 200, uuid.NewString()))
	_, _, err = f.svc.Void(f.ctx, application.VoidCommand{HoldID: cancelled.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if l := label(cancelled.ID); l != "voided" {
		t.Fatalf("voided with no captures: %s", l)
	}

	if l := label(f.post(t, transfer(ali, shop, 100, uuid.NewString())).ID); l != "posted" {
		t.Fatalf("plain transfer: %s", l)
	}
}

func TestHistory_CarriesPostedAt(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	f.post(t, hold(ali, shop, 300, uuid.NewString()))

	h, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{Limit: 10})
	must(t, err)
	if len(h.Entries) != 2 {
		t.Fatalf("entries = %d", len(h.Entries))
	}
	pending, posted := h.Entries[0], h.Entries[1] // newest first
	if pending.PostedAt != nil || posted.PostedAt == nil {
		t.Fatalf("pending posted_at=%v, posted posted_at=%v", pending.PostedAt, posted.PostedAt)
	}
}

func TestWrites_RequireIdempotencyKey(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	posted := f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h1 := f.post(t, hold(ali, shop, 100, uuid.NewString()))
	h2 := f.post(t, hold(ali, shop, 100, uuid.NewString()))

	// two keyless writes on different holds: the second must not look like a
	// reuse of the first
	for _, id := range []uuid.UUID{h1.ID, h2.ID} {
		if _, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: id}); !errdefs.Is(err, codes.IdempotencyKeyRequired) {
			t.Fatalf("capture: want IDEMPOTENCY_KEY_REQUIRED, got %v", err)
		}
		if _, _, err := f.svc.Void(f.ctx, application.VoidCommand{HoldID: id}); !errdefs.Is(err, codes.IdempotencyKeyRequired) {
			t.Fatalf("void: want IDEMPOTENCY_KEY_REQUIRED, got %v", err)
		}
	}
	if _, _, err := f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: posted.ID}); !errdefs.Is(err, codes.IdempotencyKeyRequired) {
		t.Fatalf("reverse: want IDEMPOTENCY_KEY_REQUIRED, got %v", err)
	}
}

func TestVoid_ReturnsTheSummaryAReadWouldShow(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))
	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)

	v, _, err := f.svc.Void(f.ctx, application.VoidCommand{HoldID: h.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)
	if v.Summary.Total != 500 || v.Summary.Captured != 300 || v.Summary.Settlement != domain.SettlementPartiallySettled {
		t.Fatalf("void result summary: %+v", v.Summary)
	}
}

func TestCapture_FinalReleasesTheRest(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString())) // authorize the estimate

	key := uuid.NewString()
	cmd := application.CaptureCommand{HoldID: h.ID, Amount: 300, Final: true, IdempotencyKey: key}
	c, _, err := f.svc.Capture(f.ctx, cmd) // capture the actual fare
	must(t, err)

	if b := f.balance(t, ali); b.Posted != 700 || b.PendingOut != 0 || b.Available != 700 {
		t.Fatalf("the 200 left must be released at once: %+v", b)
	}
	got, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if got.Status != domain.TransactionStatusVoided || got.Summary.Settlement != domain.SettlementPartiallySettled {
		t.Fatalf("hold must be closed as partially settled: %s %s", got.Status, got.Summary.Settlement)
	}
	if _, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 100, IdempotencyKey: uuid.NewString()}); !errdefs.Is(err, codes.TransactionNotPending) {
		t.Fatalf("a closed hold cannot be captured again, got %v", err)
	}

	again, replayed, err := f.svc.Capture(f.ctx, cmd)
	must(t, err)
	if !replayed || again.ID != c.ID {
		t.Fatalf("retry must replay the capture: replayed=%v", replayed)
	}
	cmd.Final = false
	if _, _, err := f.svc.Capture(f.ctx, cmd); !errdefs.Is(err, codes.IdempotencyKeyReused) {
		t.Fatalf("same key, different Final: want IDEMPOTENCY_KEY_REUSED, got %v", err)
	}
	f.verifyClean(t)
}

func TestCapture_OverCaptureIsRejected(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))

	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 600, Final: true, IdempotencyKey: uuid.NewString()})
	if !errdefs.Is(err, codes.CaptureExceedsHold) {
		t.Fatalf("want CAPTURE_EXCEEDS_HOLD, got %v", err)
	}
	if b := f.balance(t, ali); b.PendingOut != 500 {
		t.Fatalf("a rejected capture must leave the hold untouched: %+v", b)
	}
}

func TestStoredTimesComeFromTheDatabaseClock(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))

	before, err := f.svc.Now(f.ctx)
	must(t, err)
	h := f.post(t, hold(ali, shop, 100, uuid.NewString())) // no expires_at given
	after, err := f.svc.Now(f.ctx)
	must(t, err)

	if h.ExpiresAt == nil || h.ExpiresAt.Before(before.Add(domain.DefaultHoldTTL)) || h.ExpiresAt.After(after.Add(domain.DefaultHoldTTL)) {
		t.Fatalf("expires_at %v, want the database's now + %v (between %v and %v)", h.ExpiresAt, domain.DefaultHoldTTL, before, after)
	}
	b, err := f.svc.GetAccountBalance(f.ctx, ali)
	must(t, err)
	if b.AsOf.Before(after) {
		t.Fatalf("balance as_of %v is not the database's time of the read (after %v)", b.AsOf, after)
	}
}

func TestDatabaseRefusesAnUnbalancedTransaction(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	db := connectTestDB(t)

	commit := func(entries ...string) error {
		tx, err := db.BeginTx(f.ctx, nil)
		must(t, err)
		id := uuid.New()
		_, err = tx.ExecContext(f.ctx, `INSERT INTO ledger.transactions (id, kind) VALUES ($1, 'manual')`, id)
		must(t, err)
		for _, e := range entries {
			acc, dir, amt := cash, "debit", 100
			if e == "credit 90" {
				acc, dir, amt = ali, "credit", 90
			}
			_, err = tx.ExecContext(f.ctx, `INSERT INTO ledger.entries (transaction_id, account_id, amount, direction) VALUES ($1, $2, $3, $4)`, id, acc, amt, dir)
			must(t, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return nil
	}

	for name, entries := range map[string][]string{
		"debits differ from credits": {"debit 100", "credit 90"},
		"a single entry":             {"debit 100"},
		"no entries":                 {},
	} {
		if err := commit(entries...); err == nil || !strings.Contains(err.Error(), "does not balance") {
			t.Fatalf("%s: commit must be refused, got %v", name, err)
		}
	}
	// a balanced one commits: every application post in this suite proves it.
	// Not repeated here with raw SQL, which would bypass the balance cache and
	// leave the shared database drifted for later tests.
}

func TestDatabaseBackstops(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	usd, err := f.svc.CreateAccount(f.ctx, domain.Account{
		OwnerType: domain.OwnerSystem, OwnerID: uuid.NewString(), Currency: "USD", Type: domain.AccountAsset,
	})
	must(t, err)
	posted := f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := f.post(t, hold(ali, shop, 100, uuid.NewString()))

	refused := func(name, want string, stmts ...string) {
		t.Helper()
		tx, err := f.db.BeginTx(f.ctx, nil)
		must(t, err)
		defer tx.Rollback()
		for _, s := range stmts {
			if _, err = tx.ExecContext(f.ctx, s); err != nil {
				break
			}
		}
		if err == nil {
			err = tx.Commit()
		}
		// as a non-superuser the grants refuse first; as a superuser, the triggers
		if err == nil || !strings.Contains(err.Error(), want) && !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: want an error containing %q, got %v", name, want, err)
		}
	}
	mixed := uuid.New()
	refused("mixed currencies", "mixes 2 currencies",
		fmt.Sprintf(`INSERT INTO ledger.transactions (id, kind) VALUES ('%s', 'manual')`, mixed),
		fmt.Sprintf(`INSERT INTO ledger.entries (transaction_id, account_id, amount, direction) VALUES ('%s', '%s', 5, 'debit'), ('%s', '%s', 5, 'credit')`, mixed, usd.ID, mixed, ali))
	refused("updating a transaction", "append-only",
		fmt.Sprintf(`UPDATE ledger.transactions SET pending = true WHERE id = '%s'`, posted.ID))
	refused("moving an expiry", "append-only",
		fmt.Sprintf(`UPDATE ledger.transactions SET expires_at = now() WHERE id = '%s'`, h.ID))
	refused("closing a posted transaction", "is not pending",
		fmt.Sprintf(`INSERT INTO ledger.transactions (kind, relation, parent_id) VALUES ('voids', 'voids', '%s')`, posted.ID))
	refused("closing a hold twice", "transactions_one_close_idx",
		fmt.Sprintf(`INSERT INTO ledger.transactions (kind, relation, parent_id) VALUES ('voids', 'voids', '%s')`, h.ID),
		fmt.Sprintf(`INSERT INTO ledger.transactions (kind, relation, parent_id) VALUES ('settles', 'settles', '%s')`, h.ID))
	closer := uuid.New()
	refused("a close that moves money", "may not move money",
		fmt.Sprintf(`INSERT INTO ledger.transactions (id, kind, relation, parent_id) VALUES ('%s', 'voids', 'voids', '%s')`, closer, h.ID),
		fmt.Sprintf(`INSERT INTO ledger.entries (transaction_id, account_id, amount, direction) VALUES ('%s', '%s', 5, 'debit'), ('%s', '%s', 5, 'credit')`, closer, ali, closer, shop))
	refused("a reason on a non-void", "transactions_reason_on_voids",
		fmt.Sprintf(`INSERT INTO ledger.transactions (kind, relation, parent_id, reason) VALUES ('settles', 'settles', '%s', 'x')`, h.ID))
	refused("truncating entries", "append-only", `TRUNCATE ledger.entries CASCADE`)
	refused("truncating transactions", "append-only", `TRUNCATE ledger.transactions CASCADE`)
	refused("a negative balance", "balances_non_negative",
		fmt.Sprintf(`UPDATE ledger.balances SET pending_debits = -1 WHERE account_id = '%s'`, ali))
	refused("an unkeyed refund at the rail", "decisions_key_matches_kind",
		`INSERT INTO rails.attempts (ref, rail, intent_id, amount, currency) VALUES ('probe', 'card', gen_random_uuid(), 1, 'PKR')`,
		`INSERT INTO rails.decisions (ref, kind, amount, decision) VALUES ('probe', 'refund', 1, 'settled')`)
	refused("two fates for one transfer", "decisions_one_fate_idx",
		`INSERT INTO rails.attempts (ref, rail, intent_id, amount, currency) VALUES ('probe2', 'card', gen_random_uuid(), 1, 'PKR')`,
		`INSERT INTO rails.decisions (ref, kind, amount, decision) VALUES ('probe2', 'settle', 1, 'settled'), ('probe2', 'cancel', 1, 'cancelled')`)
	refused("a zero rail attempt", "attempts_amount_check",
		`INSERT INTO rails.attempts (ref, rail, intent_id, amount, currency) VALUES ('probe0', 'card', gen_random_uuid(), 0, 'PKR')`)
	f.verifyClean(t)
}

func TestRebuildKeepsAccountsWithNoEntries(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	empty := f.account(t, domain.AccountLiability)
	must(t, f.svc.RebuildBalances(f.ctx))
	var rows int
	must(t, f.db.QueryRowContext(f.ctx, `SELECT count(*) FROM ledger.balances WHERE account_id = $1`, empty).Scan(&rows))
	if rows != 1 {
		t.Fatalf("an account with no entries lost its balance row in a rebuild")
	}
	f.post(t, transfer(cash, empty, 10, uuid.NewString()))
	f.verifyClean(t)
}

func TestDescriptionAndMetadata(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)

	x := transfer(cash, ali, 500, uuid.NewString())
	x.Description = "Pharmacy bill #1042"
	x.Metadata = map[string]string{"clinic": "north", "bill_id": "1042"}
	posted := f.post(t, x)

	got, err := f.svc.GetTransaction(f.ctx, posted.ID)
	must(t, err)
	if got.Description != "Pharmacy bill #1042" || got.Metadata["clinic"] != "north" || got.Metadata["bill_id"] != "1042" {
		t.Fatalf("not kept: %q %v", got.Description, got.Metadata)
	}
	h, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{Limit: 1})
	must(t, err)
	if h.Entries[0].Description != "Pharmacy bill #1042" {
		t.Fatalf("statement line: %+v", h.Entries[0])
	}

	// the database keeps them as written
	_, err = connectTestDB(t).ExecContext(f.ctx, `UPDATE ledger.transactions SET description = 'edited' WHERE id = $1`, posted.ID)
	if err == nil {
		t.Fatal("a description must not be editable after posting")
	}

	long := transfer(cash, ali, 1, uuid.NewString())
	long.Description = strings.Repeat("x", domain.MaxDescription+1)
	if _, _, err := f.svc.Post(f.ctx, long); !errdefs.Is(err, codes.DescriptionTooLong) {
		t.Fatalf("want DESCRIPTION_TOO_LONG, got %v", err)
	}
	tags := transfer(cash, ali, 1, uuid.NewString())
	tags.Metadata = map[string]string{"": "empty key"}
	if _, _, err := f.svc.Post(f.ctx, tags); !errdefs.Is(err, codes.InvalidMetadata) {
		t.Fatalf("want INVALID_METADATA, got %v", err)
	}
}

func TestKeyReusedWithADifferentRequestIsRefused(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	key := uuid.NewString()
	f.post(t, transfer(cash, ali, 100, key))

	again := transfer(cash, ali, 100, key)
	again.Description = "now with a description"
	if _, _, err := f.svc.Post(f.ctx, again); !errdefs.Is(err, codes.IdempotencyKeyReused) {
		t.Fatalf("different description: want IDEMPOTENCY_KEY_REUSED, got %v", err)
	}
	other := transfer(cash, ali, 100, key)
	other.ManagedBy = "payments" // same money, handed to a module: a different request
	if _, _, err := f.svc.Post(f.ctx, other); !errdefs.Is(err, codes.IdempotencyKeyReused) {
		t.Fatalf("different manager: want IDEMPOTENCY_KEY_REUSED, got %v", err)
	}
	if _, replayed, err := f.svc.Post(f.ctx, transfer(cash, ali, 100, key)); err != nil || !replayed {
		t.Fatalf("the same request must still replay: replayed=%v err=%v", replayed, err)
	}
}

func TestHistoryFilters(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)

	f.post(t, transfer(cash, ali, 1000, uuid.NewString())) // kind transfer
	pay := transfer(ali, shop, 100, uuid.NewString())
	pay.Kind = kindPayment
	f.post(t, pay)
	mid, err := f.svc.Now(f.ctx)
	must(t, err)
	pay2 := transfer(ali, shop, 50, uuid.NewString())
	pay2.Kind = kindPayment
	f.post(t, pay2)

	all, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{})
	must(t, err)
	payments, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{Kind: kindPayment})
	must(t, err)
	recent, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{From: &mid})
	must(t, err)
	early, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{To: &mid})
	must(t, err)
	if len(all.Entries) != 3 || len(payments.Entries) != 2 || len(recent.Entries) != 1 || len(early.Entries) != 2 {
		t.Fatalf("all=%d payments=%d recent=%d early=%d", len(all.Entries), len(payments.Entries), len(recent.Entries), len(early.Entries))
	}
	if recent.Entries[0].Amount != 50 {
		t.Fatalf("from filter: %+v", recent.Entries[0])
	}
	if _, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{From: &mid, To: &mid}); !errdefs.Is(err, codes.InvalidDateRange) {
		t.Fatalf("empty range: want INVALID_DATE_RANGE, got %v", err)
	}
}

func TestEffectiveAt(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	now, err := f.svc.Now(f.ctx)
	must(t, err)

	plain := f.post(t, transfer(cash, ali, 100, uuid.NewString()))
	if plain.EffectiveAt == nil || plain.EffectiveAt.Sub(plain.CreatedAt).Abs() > time.Second {
		t.Fatalf("unset effective_at must be when it was recorded: %v vs %v", plain.EffectiveAt, plain.CreatedAt)
	}

	friday := now.AddDate(0, 0, -3)
	late := transfer(cash, ali, 200, uuid.NewString())
	late.EffectiveAt = &friday
	backdated := f.post(t, late)
	if !backdated.EffectiveAt.Equal(friday) || backdated.CreatedAt.Before(now) {
		t.Fatalf("backdated: effective %v (want %v), created %v", backdated.EffectiveAt, friday, backdated.CreatedAt)
	}

	from, to := friday.Add(-time.Hour), friday.Add(time.Hour)
	h, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{From: &from, To: &to})
	must(t, err)
	if len(h.Entries) != 1 || h.Entries[0].Amount != 200 || !h.Entries[0].EffectiveAt.Equal(friday) {
		t.Fatalf("history by effective date: %+v", h.Entries)
	}

	future := now.Add(24 * time.Hour)
	ahead := transfer(cash, ali, 1, uuid.NewString())
	ahead.EffectiveAt = &future
	if _, _, err := f.svc.Post(f.ctx, ahead); !errdefs.Is(err, codes.EffectiveAtInFuture) {
		t.Fatalf("future: want EFFECTIVE_AT_IN_FUTURE, got %v", err)
	}
	ancient := now.Add(-application.DefaultPolicy.MaxBackdate - time.Hour)
	old := transfer(cash, ali, 1, uuid.NewString())
	old.EffectiveAt = &ancient
	if _, _, err := f.svc.Post(f.ctx, old); !errdefs.Is(err, codes.EffectiveAtTooOld) {
		t.Fatalf("too old: want EFFECTIVE_AT_TOO_OLD, got %v", err)
	}
	f.verifyClean(t)
}

// ---- story 11b: kind is product-owned ----

func TestPost_KindIsProductOwned(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)

	x := transfer(cash, ali, 100, uuid.NewString())
	x.Kind = "pharmacy_sale"
	if got := f.post(t, x); got.Kind != "pharmacy_sale" {
		t.Fatalf("kind = %s, want pharmacy_sale", got.Kind)
	}

	x = transfer(cash, ali, 100, uuid.NewString())
	x.Kind = ""
	if _, _, err := f.svc.Post(f.ctx, x); !errdefs.Is(err, codes.InvalidTransactionKind) {
		t.Fatalf("want INVALID_TRANSACTION_KIND, got %v", err)
	}
}

func TestReverse_ChildCarriesCallerKindAndRelation(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	sara := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 100, uuid.NewString()))
	pay := f.post(t, transfer(ali, sara, 100, uuid.NewString()))

	rev, _, err := f.svc.Reverse(f.ctx, application.ReverseCommand{
		Kind: "pharmacy_return", OriginalID: pay.ID, IdempotencyKey: uuid.NewString(),
	})
	must(t, err)
	if rev.Kind != "pharmacy_return" || rev.Relation == nil || *rev.Relation != domain.RelationReverses {
		t.Fatalf("%+v", rev)
	}
}

// ---- story 20: summaries and history ----

func TestSummary_TracksCapturesAndReversals(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))

	h := f.post(t, hold(ali, shop, 500, uuid.NewString()))
	if h.Summary.Total != 500 || h.Summary.Remaining != 500 {
		t.Fatalf("fresh summary: %+v", h.Summary)
	}

	cap, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: h.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)
	got, err := f.svc.GetTransaction(f.ctx, h.ID)
	must(t, err)
	if got.Summary.Captured != 300 || got.Summary.Remaining != 200 {
		t.Fatalf("after capture: %+v", got.Summary)
	}

	_, _, err = f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: cap.ID, Amount: 100, IdempotencyKey: uuid.NewString()})
	must(t, err)
	capNow, err := f.svc.GetTransaction(f.ctx, cap.ID)
	must(t, err)
	if capNow.Summary.Total != 300 || capNow.Summary.Reversed != 100 || capNow.Summary.Remaining != 200 {
		t.Fatalf("capture after partial refund: %+v", capNow.Summary)
	}
}

func TestHistory_PagesNewestFirst(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	for i := 0; i < 7; i++ {
		f.post(t, transfer(cash, ali, int64(100+i), uuid.NewString()))
	}

	var seen []int64
	var before int64
	pages := 0
	for {
		h, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{Before: before, Limit: 3})
		must(t, err)
		pages++
		for _, e := range h.Entries {
			seen = append(seen, e.Seq)
		}
		if h.NextBefore == 0 {
			break
		}
		before = h.NextBefore
	}

	if pages != 3 || len(seen) != 7 {
		t.Fatalf("pages=%d entries=%d", pages, len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] >= seen[i-1] {
			t.Fatalf("not strictly descending at %d: %v", i, seen)
		}
	}
	h, err := f.svc.History(f.ctx, ali, domain.HistoryFilter{Limit: 1})
	must(t, err)
	if h.Entries[0].Amount != 106 || h.Entries[0].Direction != domain.EntryDirectionCredit {
		t.Fatalf("newest entry: %+v", h.Entries[0])
	}
	// 7 entries in pages of 7: no promise of an empty next page
	h, err = f.svc.History(f.ctx, ali, domain.HistoryFilter{Limit: 7})
	must(t, err)
	if len(h.Entries) != 7 || h.NextBefore != 0 {
		t.Fatalf("exact page: %d entries, next %d", len(h.Entries), h.NextBefore)
	}
}

func TestIdempotencyKeyLength(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	if _, _, err := f.svc.Post(f.ctx, transfer(cash, ali, 1, strings.Repeat("k", domain.MaxIdempotencyKey+1))); !errdefs.Is(err, codes.IdempotencyKeyTooLong) {
		t.Fatalf("want IDEMPOTENCY_KEY_TOO_LONG, got %v", err)
	}
}

func TestHistory_UnknownAccount(t *testing.T) {
	f := setup(t)
	_, err := f.svc.History(f.ctx, uuid.New(), domain.HistoryFilter{Limit: 10})
	if !errdefs.Is(err, codes.AccountNotFound) {
		t.Fatalf("want ACCOUNT_NOT_FOUND, got %v", err)
	}
}

func TestBalance_UnknownAccount(t *testing.T) {
	f := setup(t)
	if _, err := f.svc.GetAccountBalance(f.ctx, uuid.New()); !errdefs.Is(err, codes.AccountNotFound) {
		t.Fatalf("want ACCOUNT_NOT_FOUND, got %v", err)
	}
}

// ---- balance checkpoints ----

// checkpointOff counts accounts whose checkpoint differs from the balance
// cache; right after advancing past every row they must agree.
func (f fixture) checkpointOff(t *testing.T) int {
	t.Helper()
	var n int
	must(t, f.db.QueryRowContext(f.ctx, `
		SELECT count(*) FROM ledger.balances b
		LEFT JOIN ledger.balance_checkpoints c ON c.account_id = b.account_id
		WHERE b.debits <> COALESCE(c.debits, 0) OR b.credits <> COALESCE(c.credits, 0)
		   OR b.pending_debits <> COALESCE(c.pending_debits, 0) OR b.pending_credits <> COALESCE(c.pending_credits, 0)`).Scan(&n))
	return n
}

func (f fixture) advanceAll(t *testing.T) {
	t.Helper()
	_, _, err := f.svc.AdvanceCheckpoint(f.ctx, time.Now().Add(time.Hour))
	must(t, err)
}

func TestCheckpoint_FoldsClosesAcrossTheWatermark(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 10000, uuid.NewString()))
	voided := f.post(t, hold(ali, shop, 500, uuid.NewString()))
	captured := f.post(t, hold(ali, shop, 700, uuid.NewString()))
	_, _, err := f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: captured.ID, Amount: 300, IdempotencyKey: uuid.NewString()})
	must(t, err)
	l := adapter.NewLedger(f.svc)
	pay := api.AsModule(f.ctx, "payments")
	inPlace := managedHold(t, f, l, ali, shop, 900, nil)
	f.advanceAll(t)
	if n := f.checkpointOff(t); n != 0 {
		t.Fatalf("%d accounts off after the first advance", n)
	}

	// every hold above closes after the watermark: its old entries change
	// meaning without a new entry being written
	_, _, err = f.svc.Void(f.ctx, application.VoidCommand{HoldID: voided.ID, IdempotencyKey: uuid.NewString()})
	must(t, err)
	_, _, err = f.svc.Capture(f.ctx, application.CaptureCommand{HoldID: captured.ID, Amount: 100, Final: true, IdempotencyKey: uuid.NewString()})
	must(t, err)
	_, err = l.Settle(pay, api.Settle{IdempotencyKey: uuid.NewString(), TransactionID: inPlace.ID})
	must(t, err)

	rep, err := f.svc.Reconcile(f.ctx, time.Now().Add(time.Hour))
	must(t, err)
	for _, x := range rep.Findings {
		if x.Kind == domain.FindingBalanceDrift || x.Kind == domain.FindingTrialBalance {
			t.Fatalf("healthy ledger reported: %+v", x)
		}
	}
	f.advanceAll(t)
	if n := f.checkpointOff(t); n != 0 {
		t.Fatalf("%d accounts off after folding the closes", n)
	}
	f.verifyClean(t)
}

func TestCheckpoint_DriftIsFoundAndAStaleCheckpointIsNot(t *testing.T) {
	f := setup(t)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	f.advanceAll(t)

	driftOn := func() []uuid.UUID {
		rep, err := f.svc.Reconcile(f.ctx, time.Now().Add(time.Hour))
		must(t, err)
		var out []uuid.UUID
		for _, x := range rep.Findings {
			if x.Kind == domain.FindingBalanceDrift && strings.Contains(x.Detail, ali.String()) {
				out = append(out, ali)
			}
		}
		return out
	}

	// a stale checkpoint narrows the search wrongly; the entries still decide
	_, err := f.db.ExecContext(f.ctx, `UPDATE ledger.balance_checkpoints SET credits = credits + 7 WHERE account_id = $1`, ali)
	must(t, err)
	if d := driftOn(); len(d) != 0 {
		t.Fatal("a stale checkpoint alone must not report drift")
	}
	must(t, f.svc.RebuildBalances(f.ctx))
	if n := f.checkpointOff(t); n != 0 {
		t.Fatalf("rebuild must reset the checkpoint, %d accounts off", n)
	}

	// a cache that no longer matches its entries is drift
	_, err = f.db.ExecContext(f.ctx, `UPDATE ledger.balances SET credits = credits + 7 WHERE account_id = $1`, ali)
	must(t, err)
	if d := driftOn(); len(d) != 1 {
		t.Fatal("want balance_drift on the corrupted account")
	}
	must(t, f.svc.RebuildBalances(f.ctx))
	f.verifyClean(t)
}

func TestManaged_PagesAModulesTransactions(t *testing.T) {
	f := setup(t)
	l := adapter.NewLedger(f.svc)
	cash, from, to := f.account(t, domain.AccountAsset), f.account(t, domain.AccountLiability), f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, from, 10_000, uuid.NewString()))
	module := "probe-" + uuid.NewString()[:8]
	var mine []uuid.UUID
	for i := range 3 {
		res, err := l.Post(api.AsModule(f.ctx, module), api.PostTransaction{
			IdempotencyKey: uuid.NewString(), Kind: "payment", Status: string(domain.TransactionStatusPending), Managed: true,
			Entries: []api.EntryInput{
				{AccountID: from, Amount: int64(100 * (i + 1)), Direction: string(domain.EntryDirectionDebit)},
				{AccountID: to, Amount: int64(100 * (i + 1)), Direction: string(domain.EntryDirectionCredit)},
			},
		})
		must(t, err)
		mine = append(mine, res.Transaction.ID)
	}
	_, err := l.Settle(api.AsModule(f.ctx, module), api.Settle{IdempotencyKey: uuid.NewString(), TransactionID: mine[1]})
	must(t, err)
	f.post(t, transfer(from, to, 50, uuid.NewString())) // unmanaged: not listed

	var got []api.TransactionState
	for after, pages := uuid.Nil, 0; ; pages++ {
		page, err := l.Transactions(f.ctx, api.TransactionQuery{ManagedBy: module, After: after, Limit: 2})
		must(t, err)
		got = append(got, page.Transactions...)
		if !page.More {
			if pages != 1 {
				t.Fatalf("pages = %d, want 2", pages+1)
			}
			break
		}
		after = page.Transactions[len(page.Transactions)-1].ID
	}
	if len(got) != 3 {
		t.Fatalf("listed %d, want 3 (the settles row is not listed): %+v", len(got), got)
	}
	for i, s := range got {
		want := "pending"
		if i == 1 {
			want = "posted"
		}
		if s.ID != mine[i] || s.Status != want || s.Total != int64(100*(i+1)) || s.Currency != "PKR" {
			t.Fatalf("transaction %d: %+v", i, s)
		}
	}
	if _, err := l.Transactions(f.ctx, api.TransactionQuery{}); !errdefs.Is(err, codes.CallerRequired) {
		t.Fatalf("no module: want CALLER_REQUIRED, got %v", err)
	}
}
