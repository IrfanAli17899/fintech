package domain

import (
	"github.com/irfanali17899/fintech/ledger/codes"
	"strings"
	"testing"

	"github.com/irfanali17899/fintech/platform/errdefs"
)

func TestAccount_Validate(t *testing.T) {
	valid := Account{OwnerType: OwnerCustomer, OwnerID: "ali", Currency: "PKR", Type: AccountLiability}

	tests := []struct {
		name     string
		mutate   func(*Account)
		wantCode string
	}{
		{"valid", func(*Account) {}, ""},
		{"bad type", func(a *Account) { a.Type = "savings" }, codes.InvalidAccountType},
		{"bad owner type", func(a *Account) { a.OwnerType = "robot" }, codes.InvalidOwnerType},
		{"empty owner id", func(a *Account) { a.OwnerID = "" }, codes.OwnerIDRequired},
		{"lowercase currency", func(a *Account) { a.Currency = "pkr" }, codes.InvalidCurrency},
		{"short currency", func(a *Account) { a.Currency = "PK" }, codes.InvalidCurrency},
		{"not an ISO 4217 code", func(a *Account) { a.Currency = "ABC" }, codes.InvalidCurrency},
		{"owner id too long", func(a *Account) { a.OwnerID = strings.Repeat("x", MaxOwnerID+1) }, codes.OwnerIDTooLong},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := valid
			tc.mutate(&a)
			err := a.Validate()
			if tc.wantCode == "" && err != nil {
				t.Fatalf("expected valid, got %v", err)
			}
			if tc.wantCode != "" && !errdefs.Is(err, tc.wantCode) {
				t.Fatalf("want %s, got %v", tc.wantCode, err)
			}
		})
	}
}
