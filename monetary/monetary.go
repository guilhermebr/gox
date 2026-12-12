package monetary

import (
	"encoding/json"
	"fmt"
	"math/big"
)

// Monetary is the high-precision layer: an exact amount of an Asset as an
// integer of any size in the asset's smallest unit (wei for ETH, satoshi for
// BTC), for values an int64 does not hold. For the money of a product, use
// Money.
//
// It is an immutable value: no method changes it, and none shares its integer
// with the caller. The zero Monetary has no amount and no asset; it never
// panics and its operations return ErrNilAmount.
type Monetary struct {
	asset  Asset
	amount *big.Int
}

// NewMonetary returns the amount, in the asset's smallest unit. Amounts are
// signed. The integer is copied.
func NewMonetary(asset Asset, amount *big.Int) (Monetary, error) {
	if asset.IsZero() {
		return Monetary{}, fmt.Errorf("%w: no asset", ErrInvalidAsset)
	}
	if amount == nil {
		return Monetary{}, ErrNilAmount
	}
	return Monetary{asset: asset, amount: new(big.Int).Set(amount)}, nil
}

// ParseMonetary returns the amount a canonical decimal string names in the
// asset: an optional minus, digits, and optionally a point with at most
// Precision digits. More fraction digits is ErrPrecision, never a truncation.
func ParseMonetary(asset Asset, decimal string) (Monetary, error) {
	if asset.IsZero() {
		return Monetary{}, fmt.Errorf("%w: no asset", ErrInvalidAsset)
	}
	neg, whole, frac, err := splitDecimal(decimal)
	if err != nil {
		return Monetary{}, fmt.Errorf("parse %q as %s: %w", decimal, asset.name, err)
	}
	if len(frac) > asset.precision {
		return Monetary{}, fmt.Errorf("parse %q as %s: %w", decimal, asset.name, ErrPrecision)
	}
	if len(whole) > maxMonetaryDigits {
		return Monetary{}, fmt.Errorf("parse %q as %s: %w", decimal, asset.name, ErrOverflow)
	}
	digits := whole + frac
	for i := len(frac); i < asset.precision; i++ {
		digits += "0"
	}
	amount, _ := new(big.Int).SetString(digits, 10)
	if neg {
		amount.Neg(amount)
	}
	return Monetary{asset: asset, amount: amount}, nil
}

// maxMonetaryDigits bounds the digits before the point that ParseMonetary and
// UnmarshalJSON read, so a hostile input cannot make them build an integer of any size.
const maxMonetaryDigits = 78 // 2^256 has 78 digits

// Asset returns the asset the amount is denominated in.
func (m Monetary) Asset() Asset { return m.asset }

// Amount returns a copy of the amount in the asset's smallest unit, or nil for
// the zero Monetary.
func (m Monetary) Amount() *big.Int {
	if m.amount == nil {
		return nil
	}
	return new(big.Int).Set(m.amount)
}

// IsSet reports whether m has an amount; false for the zero Monetary.
func (m Monetary) IsSet() bool { return m.amount != nil }

// same reports the error of an operation between m and o, or nil.
func (m Monetary) same(o Monetary) error {
	if m.amount == nil || o.amount == nil {
		return ErrNilAmount
	}
	if m.asset != o.asset {
		return fmt.Errorf("%w: %s and %s", ErrAssetMismatch, m.asset.name, o.asset.name)
	}
	return nil
}

// Add returns m + o. Both must be of the same asset: same name and precision.
func (m Monetary) Add(o Monetary) (Monetary, error) {
	if err := m.same(o); err != nil {
		return Monetary{}, fmt.Errorf("add: %w", err)
	}
	return Monetary{asset: m.asset, amount: new(big.Int).Add(m.amount, o.amount)}, nil
}

// Sub returns m - o, which may be negative. Both must be of the same asset.
func (m Monetary) Sub(o Monetary) (Monetary, error) {
	if err := m.same(o); err != nil {
		return Monetary{}, fmt.Errorf("sub: %w", err)
	}
	return Monetary{asset: m.asset, amount: new(big.Int).Sub(m.amount, o.amount)}, nil
}

// Mul returns m multiplied by an integer, which may be negative.
func (m Monetary) Mul(factor *big.Int) (Monetary, error) {
	if m.amount == nil || factor == nil {
		return Monetary{}, fmt.Errorf("mul: %w", ErrNilAmount)
	}
	return Monetary{asset: m.asset, amount: new(big.Int).Mul(m.amount, factor)}, nil
}

// QuoRem divides m by an integer and returns both parts: the quotient,
// truncated toward zero, and the remainder, with the sign of m, so that
// quo*divisor + rem == m. Nothing is dropped: the caller decides where the
// remainder goes.
func (m Monetary) QuoRem(divisor *big.Int) (quo, rem Monetary, err error) {
	if m.amount == nil || divisor == nil {
		return Monetary{}, Monetary{}, fmt.Errorf("quorem: %w", ErrNilAmount)
	}
	if divisor.Sign() == 0 {
		return Monetary{}, Monetary{}, fmt.Errorf("quorem: %w", ErrDivisionByZero)
	}
	q, r := new(big.Int).QuoRem(m.amount, divisor, new(big.Int))
	return Monetary{asset: m.asset, amount: q}, Monetary{asset: m.asset, amount: r}, nil
}

// Neg returns -m.
func (m Monetary) Neg() (Monetary, error) {
	if m.amount == nil {
		return Monetary{}, fmt.Errorf("neg: %w", ErrNilAmount)
	}
	return Monetary{asset: m.asset, amount: new(big.Int).Neg(m.amount)}, nil
}

// IsZero reports whether the amount is exactly zero; false for the zero Monetary.
func (m Monetary) IsZero() bool { return m.amount != nil && m.amount.Sign() == 0 }

// Sign returns -1, 0 or +1 by the sign of the amount; 0 for the zero Monetary.
func (m Monetary) Sign() int {
	if m.amount == nil {
		return 0
	}
	return m.amount.Sign()
}

// Cmp compares m with o: -1 when m < o, 0 when equal, +1 when m > o. Both must
// be of the same asset.
func (m Monetary) Cmp(o Monetary) (int, error) {
	if err := m.same(o); err != nil {
		return 0, fmt.Errorf("cmp: %w", err)
	}
	return m.amount.Cmp(o.amount), nil
}

// Equal reports whether both have the same asset and the same amount. Two zero
// Monetary are equal.
func (m Monetary) Equal(o Monetary) bool {
	if m.amount == nil || o.amount == nil {
		return m.amount == nil && o.amount == nil && m.asset == o.asset
	}
	return m.asset == o.asset && m.amount.Cmp(o.amount) == 0
}

// Int64 returns the amount as an int64, and false when m has no amount or it
// does not fit.
func (m Monetary) Int64() (int64, bool) {
	if m.amount == nil || !m.amount.IsInt64() {
		return 0, false
	}
	return m.amount.Int64(), true
}

// Decimal returns the amount as a canonical decimal with all the fraction
// digits of the asset ("0.00123456"), which ParseMonetary reads back.
func (m Monetary) Decimal() (string, error) {
	if m.amount == nil {
		return "", ErrNilAmount
	}
	return formatDigits(m.amount.Sign() < 0, new(big.Int).Abs(m.amount).String(), m.asset.precision), nil
}

// String is for logs and test failures: "BTC 0.00123456", or "(no amount)"
// for the zero Monetary.
func (m Monetary) String() string {
	d, err := m.Decimal()
	if err != nil {
		return "(no amount)"
	}
	return m.asset.name + " " + d
}

// monetaryJSON is Monetary on the wire: the asset by name and the amount as a
// string of the integer in the smallest unit.
type monetaryJSON struct {
	Asset  string `json:"asset"`
	Amount string `json:"amount"`
}

// MarshalJSON encodes m as {"asset": "BTC", "amount": "123456"}: the name of
// the asset and the integer of its smallest unit as a string. It has a value
// receiver, so a Monetary and a *Monetary encode the same. The zero Monetary
// is an error.
func (m Monetary) MarshalJSON() ([]byte, error) {
	if m.amount == nil {
		return nil, ErrNilAmount
	}
	return json.Marshal(monetaryJSON{Asset: m.asset.name, Amount: m.amount.String()})
}

// UnmarshalJSON decodes what MarshalJSON writes. The asset is looked up by
// name among WellKnownAssets, so the precision is this package's and never
// the payload's; an unknown name is ErrInvalidAsset.
func (m *Monetary) UnmarshalJSON(data []byte) error {
	var in monetaryJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return fmt.Errorf("monetary: decode: %w", err)
	}
	asset, ok := assetsByName[in.Asset] // exact: the wire carries the canonical name
	if !ok {
		return fmt.Errorf("%w: %q is not a well-known asset", ErrInvalidAsset, in.Asset)
	}
	neg, whole, frac, err := splitDecimal(in.Amount)
	if err != nil || frac != "" {
		return fmt.Errorf("monetary: decode amount %q: %w", in.Amount, ErrInvalidDecimal)
	}
	if len(whole) > maxMonetaryDigits+asset.precision {
		return fmt.Errorf("monetary: decode amount: %w", ErrOverflow)
	}
	amount, _ := new(big.Int).SetString(whole, 10)
	if neg {
		amount.Neg(amount)
	}
	*m = Monetary{asset: asset, amount: amount}
	return nil
}
