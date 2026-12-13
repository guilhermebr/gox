package monetary

import (
	"fmt"
	"math/big"
)

// Rounding says what happens to the part of a result smaller than one minor
// unit. Every operation that can lose precision takes one; the zero Rounding
// is not a mode and is refused with ErrInvalidRounding.
type Rounding uint8

// The rounding modes.
const (
	// RoundHalfEven rounds to the nearest unit, and a tie to the even one
	// (banker's rounding): 0.5 → 0, 1.5 → 2, 2.5 → 2.
	RoundHalfEven Rounding = iota + 1
	// RoundHalfUp rounds to the nearest unit, and a tie away from zero:
	// 0.5 → 1, -0.5 → -1.
	RoundHalfUp
	// RoundHalfDown rounds to the nearest unit, and a tie toward zero:
	// 0.5 → 0, -0.5 → 0.
	RoundHalfDown
	// RoundUp rounds away from zero: 0.1 → 1, -0.1 → -1.
	RoundUp
	// RoundDown rounds toward zero (truncates): 0.9 → 0, -0.9 → 0.
	RoundDown
	// RoundCeiling rounds toward positive infinity: 0.1 → 1, -0.9 → 0.
	RoundCeiling
	// RoundFloor rounds toward negative infinity: 0.9 → 0, -0.1 → -1.
	RoundFloor
)

// Valid reports whether r is one of the rounding modes.
func (r Rounding) Valid() bool { return r >= RoundHalfEven && r <= RoundFloor }

// String returns the name of the mode.
func (r Rounding) String() string {
	switch r {
	case RoundHalfEven:
		return "half_even"
	case RoundHalfUp:
		return "half_up"
	case RoundHalfDown:
		return "half_down"
	case RoundUp:
		return "up"
	case RoundDown:
		return "down"
	case RoundCeiling:
		return "ceiling"
	case RoundFloor:
		return "floor"
	}
	return "invalid"
}

var (
	bigOne = big.NewInt(1)
	bigTen = big.NewInt(10)
)

// roundQuo returns num/den rounded by mode. den is not zero and mode is valid.
func roundQuo(num, den *big.Int, mode Rounding) *big.Int {
	if den.Sign() < 0 {
		num, den = new(big.Int).Neg(num), new(big.Int).Neg(den)
	}
	q, r := new(big.Int).QuoRem(num, den, new(big.Int)) // truncated toward zero; r has the sign of num
	if r.Sign() == 0 {
		return q
	}
	neg := num.Sign() < 0
	half := new(big.Int).Abs(r)
	half.Lsh(half, 1)
	tie := half.Cmp(den) // -1 below half, 0 exactly half, +1 above half
	away := false
	switch mode {
	case RoundHalfEven:
		away = tie > 0 || (tie == 0 && q.Bit(0) == 1)
	case RoundHalfUp:
		away = tie >= 0
	case RoundHalfDown:
		away = tie > 0
	case RoundUp:
		away = true
	case RoundDown:
		away = false
	case RoundCeiling:
		away = !neg
	case RoundFloor:
		away = neg
	}
	if away {
		if neg {
			q.Sub(q, bigOne)
		} else {
			q.Add(q, bigOne)
		}
	}
	return q
}

// Rate is an exact fraction an amount is multiplied by: a tax rate, a
// percentage, a unit price per thousand, an exchange rate. The zero Rate is
// not a rate and is refused with ErrInvalidRate.
type Rate struct{ num, den *big.Int }

// NewRate returns the rate num/den, such as NewRate(725, 10000) for 7.25%.
func NewRate(num, den int64) (Rate, error) {
	if den == 0 {
		return Rate{}, fmt.Errorf("%w: zero denominator", ErrInvalidRate)
	}
	return Rate{num: big.NewInt(num), den: big.NewInt(den)}, nil
}

// MaxRateDigits is the most fraction digits ParseRate accepts.
const MaxRateDigits = 18

// ParseRate returns the rate a canonical decimal string names ("0.0725",
// "5.4321", "-1"), with at most MaxRateDigits fraction digits. It is how a
// rate, a unit price or a quantity arrives from a contract, where decimals
// travel as strings.
func ParseRate(decimal string) (Rate, error) {
	neg, whole, frac, err := splitDecimal(decimal)
	if err != nil {
		return Rate{}, fmt.Errorf("parse rate %q: %w", decimal, err)
	}
	if len(frac) > MaxRateDigits {
		return Rate{}, fmt.Errorf("parse rate %q: %w", decimal, ErrPrecision)
	}
	if len(whole) > 38 {
		return Rate{}, fmt.Errorf("parse rate %q: %w", decimal, ErrOverflow)
	}
	num, _ := new(big.Int).SetString(whole+frac, 10)
	if neg {
		num.Neg(num)
	}
	return Rate{num: num, den: new(big.Int).Exp(bigTen, big.NewInt(int64(len(frac))), nil)}, nil
}

// String returns the rate as a fraction, for logs: "725/10000".
func (r Rate) String() string {
	if r.num == nil || r.den == nil {
		return "(no rate)"
	}
	return r.num.String() + "/" + r.den.String()
}

// MulRate returns m multiplied by a rate, rounded to a minor unit by mode. The
// product is computed exactly before it is rounded once.
func (m Money) MulRate(rate Rate, mode Rounding) (Money, error) {
	if m.cur == nil {
		return Money{}, fmt.Errorf("mul rate: %w", ErrNoCurrency)
	}
	if rate.num == nil || rate.den == nil || rate.den.Sign() == 0 {
		return Money{}, fmt.Errorf("mul rate: %w", ErrInvalidRate)
	}
	if !mode.Valid() {
		return Money{}, fmt.Errorf("mul rate: %w", ErrInvalidRounding)
	}
	product := new(big.Int).Mul(big.NewInt(m.minor), rate.num)
	q := roundQuo(product, rate.den, mode)
	if !q.IsInt64() {
		return Money{}, fmt.Errorf("mul %s by %s: %w", m, rate, ErrOverflow)
	}
	return Money{minor: q.Int64(), cur: m.cur}, nil
}

// MulBP returns m multiplied by basis points (1 bp is 0.01%, so 725 is
// 7.25%), rounded to a minor unit by mode.
func (m Money) MulBP(bp int64, mode Rounding) (Money, error) {
	return m.MulRate(Rate{num: big.NewInt(bp), den: big.NewInt(10000)}, mode)
}

// RoundToCash returns m rounded by mode to a multiple of the currency's cash
// increment: what is payable in notes and coins (CHF 1.02 → 1.00 or 1.05).
func (m Money) RoundToCash(mode Rounding) (Money, error) {
	if m.cur == nil {
		return Money{}, fmt.Errorf("round to cash: %w", ErrNoCurrency)
	}
	if !mode.Valid() {
		return Money{}, fmt.Errorf("round to cash: %w", ErrInvalidRounding)
	}
	inc := big.NewInt(m.cur.cashIncrement)
	q := roundQuo(big.NewInt(m.minor), inc, mode)
	q.Mul(q, inc)
	if !q.IsInt64() {
		return Money{}, fmt.Errorf("round %s to cash: %w", m, ErrOverflow)
	}
	return Money{minor: q.Int64(), cur: m.cur}, nil
}
