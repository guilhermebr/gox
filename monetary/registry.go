package monetary

import "fmt"

// MaxMinorUnits is the largest scale a currency may have. Eighteen decimal
// digits is the most an int64 holds.
const MaxMinorUnits = 18

// CurrencyInfo defines one currency of a Registry. It comes from outside the
// package (a table the application owns): scales differ between ISO 4217,
// payment providers and CLDR, so the package ships none.
type CurrencyInfo struct {
	// Code is the three upper-case letters of the currency, such as "BRL".
	Code string
	// MinorUnits is the storage scale: how many decimal digits the smallest
	// stored unit has (2 for BRL, 0 for JPY). It never changes once an amount
	// was stored.
	MinorUnits int
	// DisplayDigits is how many decimal digits are shown, when it differs from
	// MinorUnits; -1 means the same as MinorUnits.
	DisplayDigits int
	// CashIncrement is the smallest amount payable in cash, in minor units
	// (5 for CHF); 0 or 1 means every minor unit is payable.
	CashIncrement int64
}

// currency is one registered currency. Money points at it, so two amounts are
// of the same currency exactly when they point at the same entry.
type currency struct {
	code          string
	minorUnits    int
	displayDigits int
	cashIncrement int64
}

// Currency is a currency of a Registry. The zero Currency is no currency:
// its methods answer empty values and amounts built from it are errors.
// Currencies are comparable with ==.
type Currency struct{ c *currency }

// IsZero reports whether c is the zero Currency, which is no currency.
func (c Currency) IsZero() bool { return c.c == nil }

// Code returns the three-letter code, or "" for the zero Currency.
func (c Currency) Code() string {
	if c.c == nil {
		return ""
	}
	return c.c.code
}

// MinorUnits returns the storage scale: the decimal digits of the smallest
// stored unit.
func (c Currency) MinorUnits() int {
	if c.c == nil {
		return 0
	}
	return c.c.minorUnits
}

// DisplayDigits returns how many decimal digits a formatter shows. The package
// itself formats nothing for people.
func (c Currency) DisplayDigits() int {
	if c.c == nil {
		return 0
	}
	return c.c.displayDigits
}

// CashIncrement returns the smallest amount payable in cash, in minor units; it
// is at least 1 for a registered currency.
func (c Currency) CashIncrement() int64 {
	if c.c == nil {
		return 0
	}
	return c.c.cashIncrement
}

// Minor returns the amount of minor units in this currency. It is the
// constructor for values read from storage or computed in code.
func (c Currency) Minor(minor int64) (Money, error) {
	if c.c == nil {
		return Money{}, ErrNoCurrency
	}
	return Money{minor: minor, cur: c.c}, nil
}

// Zero returns the amount zero in this currency.
func (c Currency) Zero() (Money, error) { return c.Minor(0) }

// Parse returns the amount a canonical decimal string names in this currency:
// an optional minus, digits, and optionally a point with at most MinorUnits
// digits ("1234.56", "-0.5", "1000"). No plus sign, spaces, exponent, grouping
// or leading zeros: anything else is ErrInvalidDecimal, and more fraction
// digits than the currency holds is ErrPrecision, never a truncation.
func (c Currency) Parse(decimal string) (Money, error) {
	if c.c == nil {
		return Money{}, ErrNoCurrency
	}
	minor, err := parseDecimal(decimal, c.c.minorUnits)
	if err != nil {
		return Money{}, fmt.Errorf("parse %q as %s: %w", decimal, c.c.code, err)
	}
	return Money{minor: minor, cur: c.c}, nil
}

// Registry is the set of currencies a process works with. It is immutable
// after NewRegistry and safe for concurrent use. A process builds one, from
// its own table, and every amount that enters it (a request, a row, a
// message) goes through the Registry, so an unknown code never becomes Money.
type Registry struct {
	byCode map[string]*currency
	codes  []string
}

// NewRegistry builds a Registry from the currency definitions. It refuses a
// code that is not three upper-case letters, a duplicate, a scale outside
// 0..MaxMinorUnits, display digits beyond the scale and a negative cash
// increment.
func NewRegistry(infos []CurrencyInfo) (*Registry, error) {
	r := &Registry{byCode: make(map[string]*currency, len(infos)), codes: make([]string, 0, len(infos))}
	for _, in := range infos {
		if !validCode(in.Code) {
			return nil, fmt.Errorf("%w: code %q is not three upper-case letters", ErrInvalidCurrency, in.Code)
		}
		if _, dup := r.byCode[in.Code]; dup {
			return nil, fmt.Errorf("%w: %s is defined twice", ErrInvalidCurrency, in.Code)
		}
		if in.MinorUnits < 0 || in.MinorUnits > MaxMinorUnits {
			return nil, fmt.Errorf("%w: %s has %d minor units; want 0 to %d", ErrInvalidCurrency, in.Code, in.MinorUnits, MaxMinorUnits)
		}
		display := in.DisplayDigits
		if display == -1 {
			display = in.MinorUnits
		}
		if display < 0 || display > in.MinorUnits {
			return nil, fmt.Errorf("%w: %s shows %d digits of %d", ErrInvalidCurrency, in.Code, in.DisplayDigits, in.MinorUnits)
		}
		if in.CashIncrement < 0 {
			return nil, fmt.Errorf("%w: %s has a negative cash increment", ErrInvalidCurrency, in.Code)
		}
		cash := in.CashIncrement
		if cash == 0 {
			cash = 1
		}
		r.byCode[in.Code] = &currency{code: in.Code, minorUnits: in.MinorUnits, displayDigits: display, cashIncrement: cash}
		r.codes = append(r.codes, in.Code)
	}
	return r, nil
}

// Currency returns the currency of a code, or ErrUnknownCurrency.
func (r *Registry) Currency(code string) (Currency, error) {
	if r == nil {
		return Currency{}, fmt.Errorf("%w: %q (nil Registry)", ErrUnknownCurrency, code)
	}
	c, ok := r.byCode[code]
	if !ok {
		return Currency{}, fmt.Errorf("%w: %q", ErrUnknownCurrency, code)
	}
	return Currency{c: c}, nil
}

// Codes returns the registered codes in the order they were defined.
func (r *Registry) Codes() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.codes...)
}

// Money returns the amount of minor units in the currency of code: the
// constructor for the pair of columns (bigint, char(3)) read with pgx or sqlc.
func (r *Registry) Money(minor int64, code string) (Money, error) {
	c, err := r.Currency(code)
	if err != nil {
		return Money{}, err
	}
	return c.Minor(minor)
}

// Parse returns the amount a canonical decimal string names in the currency of
// code; see Currency.Parse.
func (r *Registry) Parse(decimal, code string) (Money, error) {
	c, err := r.Currency(code)
	if err != nil {
		return Money{}, err
	}
	return c.Parse(decimal)
}

func validCode(code string) bool {
	if len(code) != 3 {
		return false
	}
	for i := range 3 {
		if code[i] < 'A' || code[i] > 'Z' {
			return false
		}
	}
	return true
}
