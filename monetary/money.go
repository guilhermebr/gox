package monetary

import (
	"fmt"
	"math"
)

// Money is an amount of one currency: an int64 of the currency's minor units
// (centavos for BRL, yen for JPY). It is an immutable value, comparable with
// ==: two Money are equal exactly when the amount and the currency are.
//
// The zero Money has no currency. It never panics, HasCurrency reports it, and
// every operation with it returns ErrNoCurrency: there is no default currency.
// Build a Money with Currency.Minor, Currency.Parse or a Registry.
//
// Arithmetic that could overflow or lose precision returns an error or asks
// how to round; nothing is truncated silently, and no operation takes a float.
type Money struct {
	minor int64
	cur   *currency
}

// HasCurrency reports whether m is a real amount; false for the zero Money.
func (m Money) HasCurrency() bool { return m.cur != nil }

// Currency returns the currency of m; the zero Currency for the zero Money.
func (m Money) Currency() Currency { return Currency{c: m.cur} }

// Minor returns the amount in minor units; 0 for the zero Money.
func (m Money) Minor() int64 { return m.minor }

// Columns returns the pair a row stores: the minor units for a bigint column
// and the code for a char(3) column. Registry.Money reads it back.
func (m Money) Columns() (minor int64, code string) { return m.minor, m.Currency().Code() }

// IsZero reports whether m is an amount of zero in some currency. The zero
// Money is not an amount: for it IsZero is false and HasCurrency is false.
func (m Money) IsZero() bool { return m.cur != nil && m.minor == 0 }

// Sign returns -1, 0 or +1 by the sign of the amount.
func (m Money) Sign() int {
	switch {
	case m.minor < 0:
		return -1
	case m.minor > 0:
		return 1
	}
	return 0
}

// Decimal returns the amount as a canonical decimal with all the fraction
// digits of the currency ("1234.50"), which Currency.Parse reads back. It is
// for data (a CSV, a provider that takes decimals), not for the screen.
func (m Money) Decimal() (string, error) {
	if m.cur == nil {
		return "", ErrNoCurrency
	}
	return formatDecimal(m.minor, m.cur.minorUnits), nil
}

// String is for logs and test failures: "BRL 1234.50", or "(no currency)" for
// the zero Money. The package does not format for people: no symbols, no
// locale, no grouping.
func (m Money) String() string {
	if m.cur == nil {
		return "(no currency)"
	}
	return m.cur.code + " " + formatDecimal(m.minor, m.cur.minorUnits)
}

// same reports the error of an operation between m and o, or nil.
func (m Money) same(o Money) error {
	if m.cur == nil || o.cur == nil {
		return ErrNoCurrency
	}
	if m.cur != o.cur {
		return fmt.Errorf("%w: %s and %s", ErrCurrencyMismatch, m.cur.code, o.cur.code)
	}
	return nil
}

// Add returns m + o. The currencies must match; a sum beyond int64 is ErrOverflow.
func (m Money) Add(o Money) (Money, error) {
	if err := m.same(o); err != nil {
		return Money{}, fmt.Errorf("add: %w", err)
	}
	sum := m.minor + o.minor
	if (o.minor > 0 && sum < m.minor) || (o.minor < 0 && sum > m.minor) {
		return Money{}, fmt.Errorf("add %s and %s: %w", m, o, ErrOverflow)
	}
	return Money{minor: sum, cur: m.cur}, nil
}

// Sub returns m - o. The currencies must match; a difference beyond int64 is ErrOverflow.
func (m Money) Sub(o Money) (Money, error) {
	if err := m.same(o); err != nil {
		return Money{}, fmt.Errorf("sub: %w", err)
	}
	diff := m.minor - o.minor
	if (o.minor < 0 && diff < m.minor) || (o.minor > 0 && diff > m.minor) {
		return Money{}, fmt.Errorf("sub %s and %s: %w", m, o, ErrOverflow)
	}
	return Money{minor: diff, cur: m.cur}, nil
}

// Neg returns -m.
func (m Money) Neg() (Money, error) {
	if m.cur == nil {
		return Money{}, fmt.Errorf("neg: %w", ErrNoCurrency)
	}
	if m.minor == math.MinInt64 {
		return Money{}, fmt.Errorf("neg %s: %w", m, ErrOverflow)
	}
	return Money{minor: -m.minor, cur: m.cur}, nil
}

// Mul returns m multiplied by an integer (a quantity). It is exact; a product
// beyond int64 is ErrOverflow. To multiply by a fraction use MulRate or MulBP.
func (m Money) Mul(n int64) (Money, error) {
	if m.cur == nil {
		return Money{}, fmt.Errorf("mul: %w", ErrNoCurrency)
	}
	if m.minor == 0 || n == 0 {
		return Money{cur: m.cur}, nil
	}
	p := m.minor * n
	if p/n != m.minor || (m.minor == -1 && n == math.MinInt64) || (n == -1 && m.minor == math.MinInt64) {
		return Money{}, fmt.Errorf("mul %s by %d: %w", m, n, ErrOverflow)
	}
	return Money{minor: p, cur: m.cur}, nil
}

// Cmp compares m with o: -1 when m < o, 0 when equal, +1 when m > o. The
// currencies must match.
func (m Money) Cmp(o Money) (int, error) {
	if err := m.same(o); err != nil {
		return 0, fmt.Errorf("cmp: %w", err)
	}
	switch {
	case m.minor < o.minor:
		return -1, nil
	case m.minor > o.minor:
		return 1, nil
	}
	return 0, nil
}

// QuoRem divides m by an integer and returns both parts: the quotient,
// truncated toward zero, and the remainder, with the sign of m, so that
// quo*n + rem == m. The caller decides where the remainder goes; to divide
// into parts that add up, use Split.
func (m Money) QuoRem(n int64) (quo, rem Money, err error) {
	if m.cur == nil {
		return Money{}, Money{}, fmt.Errorf("quorem: %w", ErrNoCurrency)
	}
	if n == 0 {
		return Money{}, Money{}, fmt.Errorf("quorem %s: %w", m, ErrDivisionByZero)
	}
	if m.minor == math.MinInt64 && n == -1 {
		return Money{}, Money{}, fmt.Errorf("quorem %s by -1: %w", m, ErrOverflow)
	}
	return Money{minor: m.minor / n, cur: m.cur}, Money{minor: m.minor % n, cur: m.cur}, nil
}
