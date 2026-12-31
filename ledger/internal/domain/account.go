package domain

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

type AccountType string
type OwnerType string

const (
	OwnerCustomer OwnerType = "customer"
	OwnerSystem   OwnerType = "system"
	OwnerMerchant OwnerType = "merchant"

	AccountAsset     AccountType = "asset"
	AccountLiability AccountType = "liability"
	AccountRevenue   AccountType = "revenue"
	AccountExpense   AccountType = "expense"
)

var validAccountType = map[AccountType]bool{
	AccountAsset: true, AccountExpense: true, AccountLiability: true, AccountRevenue: true,
}

var validOwnerType = map[OwnerType]bool{
	OwnerCustomer: true, OwnerMerchant: true, OwnerSystem: true,
}

type Account struct {
	ID        uuid.UUID
	OwnerType OwnerType
	OwnerID   string
	Currency  string
	Type      AccountType
	CreatedAt time.Time
}

// Balance derives the account's balance figures from raw sums, signed by its
// normal balance. "In" is the direction that increases the account, "out" the
// direction that decreases it. Available deducts only outgoing holds: incoming
// pending funds are a promise, not money.
// AccountLiability, AccountRevenue: grow on credits so that's why its credits - debits
// AccountAsset, AccountExpense: grow on debits so that's why its debits - credits
func (t AccountType) Balance(s AccountSums) Balance {
	switch t {
	case AccountLiability, AccountRevenue:
		posted := s.Credits - s.Debits
		return Balance{
			Posted:     posted,
			PendingIn:  s.PendingCredits,
			PendingOut: s.PendingDebits,
			Available:  posted - s.PendingDebits,
		}
	case AccountAsset, AccountExpense:
		posted := s.Debits - s.Credits
		return Balance{
			Posted:     posted,
			PendingIn:  s.PendingDebits,
			PendingOut: s.PendingCredits,
			Available:  posted - s.PendingCredits,
		}
	default:
		panic(fmt.Sprintf("unknown account type %q", t))
	}
}
func (t AccountType) Valid() bool {
	return validAccountType[t]
}

func (o OwnerType) Valid() bool {
	return validOwnerType[o]
}

// ValidCurrency reports whether currency is an active ISO 4217 code.
func ValidCurrency(currency string) bool {
	return iso4217[currency]
}

// iso4217 is the active currency list (2026), without funds and metals codes.
var iso4217 = map[string]bool{
	"AED": true, "AFN": true, "ALL": true, "AMD": true, "ANG": true, "AOA": true, "ARS": true, "AUD": true, "AWG": true, "AZN": true, "BAM": true, "BBD": true,
	"BDT": true, "BGN": true, "BHD": true, "BIF": true, "BMD": true, "BND": true, "BOB": true, "BRL": true, "BSD": true, "BTN": true, "BWP": true, "BYN": true,
	"BZD": true, "CAD": true, "CDF": true, "CHF": true, "CLP": true, "CNY": true, "COP": true, "CRC": true, "CUP": true, "CVE": true, "CZK": true, "DJF": true,
	"DKK": true, "DOP": true, "DZD": true, "EGP": true, "ERN": true, "ETB": true, "EUR": true, "FJD": true, "FKP": true, "GBP": true, "GEL": true, "GHS": true,
	"GIP": true, "GMD": true, "GNF": true, "GTQ": true, "GYD": true, "HKD": true, "HNL": true, "HTG": true, "HUF": true, "IDR": true, "ILS": true, "INR": true,
	"IQD": true, "IRR": true, "ISK": true, "JMD": true, "JOD": true, "JPY": true, "KES": true, "KGS": true, "KHR": true, "KMF": true, "KPW": true, "KRW": true,
	"KWD": true, "KYD": true, "KZT": true, "LAK": true, "LBP": true, "LKR": true, "LRD": true, "LSL": true, "LYD": true, "MAD": true, "MDL": true, "MGA": true,
	"MKD": true, "MMK": true, "MNT": true, "MOP": true, "MRU": true, "MUR": true, "MVR": true, "MWK": true, "MXN": true, "MYR": true, "MZN": true, "NAD": true,
	"NGN": true, "NIO": true, "NOK": true, "NPR": true, "NZD": true, "OMR": true, "PAB": true, "PEN": true, "PGK": true, "PHP": true, "PKR": true, "PLN": true,
	"PYG": true, "QAR": true, "RON": true, "RSD": true, "RUB": true, "RWF": true, "SAR": true, "SBD": true, "SCR": true, "SDG": true, "SEK": true, "SGD": true,
	"SHP": true, "SLE": true, "SOS": true, "SRD": true, "SSP": true, "STN": true, "SVC": true, "SYP": true, "SZL": true, "THB": true, "TJS": true, "TMT": true,
	"TND": true, "TOP": true, "TRY": true, "TTD": true, "TWD": true, "TZS": true, "UAH": true, "UGX": true, "USD": true, "UYU": true, "UZS": true, "VES": true,
	"VND": true, "VUV": true, "WST": true, "XAF": true, "XCD": true, "XOF": true, "XPF": true, "YER": true, "ZAR": true, "ZMW": true, "ZWG": true,
}

// MaxOwnerID bounds the caller's owner reference.
const MaxOwnerID = 128

func (a Account) Validate() error {
	switch {
	case !a.Type.Valid():
		return ErrInvalidAccountType(a.Type)
	case !a.OwnerType.Valid():
		return ErrInvalidOwnerType(a.OwnerType)
	case !ValidCurrency(a.Currency):
		return ErrInvalidCurrency(a.Currency)
	case a.OwnerID == "":
		return ErrOwnerIDRequired()
	case len(a.OwnerID) > MaxOwnerID:
		return ErrOwnerIDTooLong(len(a.OwnerID))
	}
	return nil
}
