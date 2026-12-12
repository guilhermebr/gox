package monetary

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"testing"
)

// testRegistry is a registry as an application would build it from its table.
func testRegistry(t testing.TB) *Registry {
	t.Helper()
	r, err := NewRegistry([]CurrencyInfo{
		{Code: "BRL", MinorUnits: 2, DisplayDigits: -1},
		{Code: "USD", MinorUnits: 2, DisplayDigits: -1},
		{Code: "JPY", MinorUnits: 0, DisplayDigits: -1},
		{Code: "KWD", MinorUnits: 3, DisplayDigits: -1},
		{Code: "CHF", MinorUnits: 2, DisplayDigits: -1, CashIncrement: 5},
		{Code: "CLF", MinorUnits: 4, DisplayDigits: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func money(t testing.TB, r *Registry, minor int64, code string) Money {
	t.Helper()
	m, err := r.Money(minor, code)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNewRegistryRefusesBadDefinitions(t *testing.T) {
	cases := []struct {
		name  string
		infos []CurrencyInfo
	}{
		{"a lower-case code", []CurrencyInfo{{Code: "brl", MinorUnits: 2}}},
		{"a code of two letters", []CurrencyInfo{{Code: "BR", MinorUnits: 2}}},
		{"a code with a digit", []CurrencyInfo{{Code: "BR1", MinorUnits: 2}}},
		{"a duplicate", []CurrencyInfo{{Code: "BRL", MinorUnits: 2}, {Code: "BRL", MinorUnits: 2}}},
		{"a negative scale", []CurrencyInfo{{Code: "BRL", MinorUnits: -1}}},
		{"a scale beyond int64", []CurrencyInfo{{Code: "BRL", MinorUnits: 19}}},
		{"more display digits than the scale", []CurrencyInfo{{Code: "BRL", MinorUnits: 2, DisplayDigits: 3}}},
		{"display digits below -1", []CurrencyInfo{{Code: "BRL", MinorUnits: 2, DisplayDigits: -2}}},
		{"a negative cash increment", []CurrencyInfo{{Code: "BRL", MinorUnits: 2, CashIncrement: -5}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := NewRegistry(c.infos); !errors.Is(err, ErrInvalidCurrency) {
				t.Fatalf("got %v, want ErrInvalidCurrency", err)
			}
		})
	}
}

func TestRegistryKnowsItsCurrenciesAndNoOther(t *testing.T) {
	r := testRegistry(t)
	clf, err := r.Currency("CLF")
	if err != nil || clf.Code() != "CLF" || clf.MinorUnits() != 4 || clf.DisplayDigits() != 2 || clf.CashIncrement() != 1 {
		t.Fatalf("got %+v, %v", clf, err)
	}
	chf, _ := r.Currency("CHF")
	if chf.DisplayDigits() != 2 || chf.CashIncrement() != 5 {
		t.Fatalf("got display %d cash %d", chf.DisplayDigits(), chf.CashIncrement())
	}
	for _, code := range []string{"EUR", "brl", "", "BRLX"} {
		if _, err := r.Currency(code); !errors.Is(err, ErrUnknownCurrency) {
			t.Fatalf("%q: got %v, want ErrUnknownCurrency", code, err)
		}
		if _, err := r.Money(1, code); !errors.Is(err, ErrUnknownCurrency) {
			t.Fatalf("Money %q: got %v", code, err)
		}
	}
	if got := r.Codes(); len(got) != 6 || got[0] != "BRL" || got[5] != "CLF" {
		t.Fatalf("got %v", got)
	}
	var none *Registry
	if _, err := none.Currency("BRL"); !errors.Is(err, ErrUnknownCurrency) {
		t.Fatalf("nil registry: got %v", err)
	}
}

func TestTheZeroMoneyHasNoCurrencyAndEveryOperationSaysSo(t *testing.T) {
	r := testRegistry(t)
	var zero Money
	one := money(t, r, 100, "BRL")
	if zero.HasCurrency() || zero.IsZero() || !zero.Currency().IsZero() || zero.Currency().Code() != "" || zero.String() != "(no currency)" {
		t.Fatalf("the zero Money looks like an amount: %v", zero)
	}
	ops := map[string]func() error{
		"add":       func() error { _, err := zero.Add(one); return err },
		"add to":    func() error { _, err := one.Add(zero); return err },
		"sub":       func() error { _, err := one.Sub(zero); return err },
		"neg":       func() error { _, err := zero.Neg(); return err },
		"mul":       func() error { _, err := zero.Mul(2); return err },
		"cmp":       func() error { _, err := zero.Cmp(one); return err },
		"quorem":    func() error { _, _, err := zero.QuoRem(2); return err },
		"mulbp":     func() error { _, err := zero.MulBP(100, RoundHalfEven); return err },
		"cash":      func() error { _, err := zero.RoundToCash(RoundHalfEven); return err },
		"allocate":  func() error { _, err := zero.Allocate([]int64{1}, RemainderInOrder()); return err },
		"split":     func() error { _, err := zero.Split(2, RemainderInOrder()); return err },
		"split 0":   func() error { _, err := zero.Split(0, RemainderInOrder()); return err },
		"decimal":   func() error { _, err := zero.Decimal(); return err },
		"wire":      func() error { _, err := zero.Wire(); return err },
		"marshal":   func() error { _, err := json.Marshal(zero); return err },
		"zero cur":  func() error { _, err := Currency{}.Minor(1); return err },
		"parse cur": func() error { _, err := Currency{}.Parse("1"); return err },
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, ErrNoCurrency) {
			t.Errorf("%s: got %v, want ErrNoCurrency", name, err)
		}
	}
}

func TestMoneyIsComparableByAmountAndCurrency(t *testing.T) {
	r := testRegistry(t)
	a, b := money(t, r, 1050, "BRL"), money(t, r, 1050, "BRL")
	if a != b {
		t.Fatal("equal amounts of one currency differ")
	}
	if a == money(t, r, 1050, "USD") || a == money(t, r, 1051, "BRL") {
		t.Fatal("different money compares equal")
	}
	// A map key, a switch, a struct comparison: all work on the value.
	seen := map[Money]bool{a: true}
	if !seen[b] {
		t.Fatal("Money is not usable as a map key")
	}
	// The same code from another registry is another currency: one registry per process.
	other := money(t, testRegistry(t), 1050, "BRL")
	if _, err := a.Add(other); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("got %v, want ErrCurrencyMismatch", err)
	}
}

func TestParseReadsOnlyCanonicalDecimals(t *testing.T) {
	r := testRegistry(t)
	cases := []struct {
		code, in string
		want     int64
		err      error
	}{
		{"BRL", "1234.56", 123456, nil},
		{"BRL", "0.29", 29, nil},
		{"BRL", "-0.5", -50, nil},
		{"BRL", "1000", 100000, nil},
		{"BRL", "0", 0, nil},
		{"BRL", "-0", 0, ErrInvalidDecimal},
		{"BRL", "-0.00", 0, ErrInvalidDecimal},
		{"JPY", "1000", 1000, nil},
		{"KWD", "1.234", 1234, nil},
		{"BRL", "92233720368547758.07", math.MaxInt64, nil},
		{"BRL", "-92233720368547758.08", math.MinInt64, nil},
		{"BRL", "92233720368547758.08", 0, ErrOverflow},
		{"BRL", "1.005", 0, ErrPrecision},
		{"BRL", "1.500", 0, ErrPrecision},
		{"JPY", "1000.5", 0, ErrPrecision},
		{"BRL", "", 0, ErrInvalidDecimal},
		{"BRL", "+3", 0, ErrInvalidDecimal},
		{"BRL", " 7.25", 0, ErrInvalidDecimal},
		{"BRL", ".5", 0, ErrInvalidDecimal},
		{"BRL", "1.", 0, ErrInvalidDecimal},
		{"BRL", "01.50", 0, ErrInvalidDecimal},
		{"BRL", "1e3", 0, ErrInvalidDecimal},
		{"BRL", "1,50", 0, ErrInvalidDecimal},
		{"BRL", "1.234,56", 0, ErrInvalidDecimal},
		{"BRL", "-", 0, ErrInvalidDecimal},
		{"BRL", "--1", 0, ErrInvalidDecimal},
		{"BRL", "abc", 0, ErrInvalidDecimal},
		{"BRL", "١٢", 0, ErrInvalidDecimal},
	}
	for _, c := range cases {
		t.Run(c.code+" "+c.in, func(t *testing.T) {
			got, err := r.Parse(c.in, c.code)
			if !errors.Is(err, c.err) || (c.err == nil && err != nil) {
				t.Fatalf("got %v, want %v", err, c.err)
			}
			if c.err == nil && (got.Minor() != c.want || got.Currency().Code() != c.code) {
				t.Fatalf("got %v, want %d %s", got, c.want, c.code)
			}
		})
	}
}

func TestDecimalAndStringShowEveryDigitOfTheCurrency(t *testing.T) {
	r := testRegistry(t)
	cases := []struct {
		minor         int64
		code, decimal string
	}{
		{123450, "BRL", "1234.50"},
		{5, "BRL", "0.05"},
		{-5, "BRL", "-0.05"},
		{0, "BRL", "0.00"},
		{1000, "JPY", "1000"},
		{-1, "KWD", "-0.001"},
		{math.MinInt64, "BRL", "-92233720368547758.08"},
		{math.MaxInt64, "JPY", "9223372036854775807"},
	}
	for _, c := range cases {
		m := money(t, r, c.minor, c.code)
		got, err := m.Decimal()
		if err != nil || got != c.decimal || m.String() != c.code+" "+c.decimal {
			t.Fatalf("%d %s: got %q (%v) and %q", c.minor, c.code, got, err, m.String())
		}
		back, err := r.Parse(got, c.code)
		if err != nil || back != m {
			t.Fatalf("%q did not parse back: %v, %v", got, back, err)
		}
	}
}

func TestAddSubNegMulAreExactOrFail(t *testing.T) {
	r := testRegistry(t)
	brl := func(n int64) Money { return money(t, r, n, "BRL") }
	usd := money(t, r, 1, "USD")

	if got, err := brl(1050).Add(brl(-2000)); err != nil || got != brl(-950) {
		t.Fatalf("add: %v, %v", got, err)
	}
	if got, err := brl(1050).Sub(brl(2000)); err != nil || got != brl(-950) {
		t.Fatalf("sub: %v, %v", got, err)
	}
	if got, err := brl(-7).Neg(); err != nil || got != brl(7) {
		t.Fatalf("neg: %v, %v", got, err)
	}
	if got, err := brl(-7).Mul(-3); err != nil || got != brl(21) {
		t.Fatalf("mul: %v, %v", got, err)
	}
	if got, err := brl(0).Mul(math.MinInt64); err != nil || got != brl(0) {
		t.Fatalf("mul zero: %v, %v", got, err)
	}
	if c, err := brl(1).Cmp(brl(2)); err != nil || c != -1 {
		t.Fatalf("cmp: %d, %v", c, err)
	}
	if brl(-1).Sign() != -1 || brl(0).Sign() != 0 || brl(1).Sign() != 1 || !brl(0).IsZero() || brl(1).IsZero() {
		t.Fatal("sign or zero")
	}

	mismatch := map[string]func() error{
		"add": func() error { _, err := brl(1).Add(usd); return err },
		"sub": func() error { _, err := brl(1).Sub(usd); return err },
		"cmp": func() error { _, err := brl(1).Cmp(usd); return err },
	}
	for name, op := range mismatch {
		if err := op(); !errors.Is(err, ErrCurrencyMismatch) {
			t.Errorf("%s: got %v, want ErrCurrencyMismatch", name, err)
		}
	}
	overflow := map[string]func() error{
		"add max":      func() error { _, err := brl(math.MaxInt64).Add(brl(1)); return err },
		"add min":      func() error { _, err := brl(math.MinInt64).Add(brl(-1)); return err },
		"sub min":      func() error { _, err := brl(math.MinInt64).Sub(brl(1)); return err },
		"sub max":      func() error { _, err := brl(math.MaxInt64).Sub(brl(-1)); return err },
		"sub of min":   func() error { _, err := brl(0).Sub(brl(math.MinInt64)); return err },
		"neg min":      func() error { _, err := brl(math.MinInt64).Neg(); return err },
		"mul":          func() error { _, err := brl(math.MaxInt64/2 + 1).Mul(2); return err },
		"mul min -1":   func() error { _, err := brl(math.MinInt64).Mul(-1); return err },
		"mul -1 min":   func() error { _, err := brl(-1).Mul(math.MinInt64); return err },
		"mul negative": func() error { _, err := brl(math.MinInt64 / 2).Mul(3); return err },
		"quorem min":   func() error { _, _, err := brl(math.MinInt64).QuoRem(-1); return err },
	}
	for name, op := range overflow {
		if err := op(); !errors.Is(err, ErrOverflow) {
			t.Errorf("%s: got %v, want ErrOverflow", name, err)
		}
	}
	// At the edge, exact results still work.
	if got, err := brl(math.MaxInt64).Add(brl(math.MinInt64)); err != nil || got != brl(-1) {
		t.Fatalf("max + min: %v, %v", got, err)
	}
	if got, err := brl(-1).Sub(brl(math.MinInt64)); err != nil || got != brl(math.MaxInt64) {
		t.Fatalf("-1 - min: %v, %v", got, err)
	}
}

func TestQuoRemReturnsWhatDivisionLeaves(t *testing.T) {
	r := testRegistry(t)
	brl := func(n int64) Money { return money(t, r, n, "BRL") }
	cases := []struct{ m, n, quo, rem int64 }{
		{100, 3, 33, 1},
		{-100, 3, -33, -1},
		{100, -3, -33, 1},
		{-100, -3, 33, -1},
		{99, 3, 33, 0},
		{2, 5, 0, 2},
	}
	for _, c := range cases {
		q, rem, err := brl(c.m).QuoRem(c.n)
		if err != nil || q != brl(c.quo) || rem != brl(c.rem) {
			t.Fatalf("%d / %d: got %v rem %v (%v), want %d rem %d", c.m, c.n, q, rem, err, c.quo, c.rem)
		}
		if q.Minor()*c.n+rem.Minor() != c.m {
			t.Fatalf("%d / %d: quo*n + rem != m", c.m, c.n)
		}
	}
	if _, _, err := brl(1).QuoRem(0); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("got %v, want ErrDivisionByZero", err)
	}
}

func TestEveryRoundingModeOnBothSigns(t *testing.T) {
	r := testRegistry(t)
	jpy := func(n int64) Money { return money(t, r, n, "JPY") }
	// amount * num/10 for amounts that end exactly at .5, below and above it.
	cases := []struct {
		num  int64 // tenths
		want map[Rounding]int64
	}{
		{5, map[Rounding]int64{RoundHalfEven: 0, RoundHalfUp: 1, RoundHalfDown: 0, RoundUp: 1, RoundDown: 0, RoundCeiling: 1, RoundFloor: 0}},
		{15, map[Rounding]int64{RoundHalfEven: 2, RoundHalfUp: 2, RoundHalfDown: 1, RoundUp: 2, RoundDown: 1, RoundCeiling: 2, RoundFloor: 1}},
		{25, map[Rounding]int64{RoundHalfEven: 2, RoundHalfUp: 3, RoundHalfDown: 2, RoundUp: 3, RoundDown: 2, RoundCeiling: 3, RoundFloor: 2}},
		{14, map[Rounding]int64{RoundHalfEven: 1, RoundHalfUp: 1, RoundHalfDown: 1, RoundUp: 2, RoundDown: 1, RoundCeiling: 2, RoundFloor: 1}},
		{16, map[Rounding]int64{RoundHalfEven: 2, RoundHalfUp: 2, RoundHalfDown: 2, RoundUp: 2, RoundDown: 1, RoundCeiling: 2, RoundFloor: 1}},
		{-5, map[Rounding]int64{RoundHalfEven: 0, RoundHalfUp: -1, RoundHalfDown: 0, RoundUp: -1, RoundDown: 0, RoundCeiling: 0, RoundFloor: -1}},
		{-15, map[Rounding]int64{RoundHalfEven: -2, RoundHalfUp: -2, RoundHalfDown: -1, RoundUp: -2, RoundDown: -1, RoundCeiling: -1, RoundFloor: -2}},
		{-25, map[Rounding]int64{RoundHalfEven: -2, RoundHalfUp: -3, RoundHalfDown: -2, RoundUp: -3, RoundDown: -2, RoundCeiling: -2, RoundFloor: -3}},
		{-14, map[Rounding]int64{RoundHalfEven: -1, RoundHalfUp: -1, RoundHalfDown: -1, RoundUp: -2, RoundDown: -1, RoundCeiling: -1, RoundFloor: -2}},
		{-16, map[Rounding]int64{RoundHalfEven: -2, RoundHalfUp: -2, RoundHalfDown: -2, RoundUp: -2, RoundDown: -1, RoundCeiling: -1, RoundFloor: -2}},
		{20, map[Rounding]int64{RoundHalfEven: 2, RoundHalfUp: 2, RoundHalfDown: 2, RoundUp: 2, RoundDown: 2, RoundCeiling: 2, RoundFloor: 2}},
	}
	for _, c := range cases {
		rate, err := NewRate(c.num, 10)
		if err != nil {
			t.Fatal(err)
		}
		for mode, want := range c.want {
			got, err := jpy(1).MulRate(rate, mode)
			if err != nil || got != jpy(want) {
				t.Errorf("%d/10 %s: got %v (%v), want %d", c.num, mode, got, err, want)
			}
			// A negative denominator is the same fraction.
			neg, _ := NewRate(-c.num, -10)
			if got, err := jpy(1).MulRate(neg, mode); err != nil || got != jpy(want) {
				t.Errorf("%d/-10 %s: got %v (%v), want %d", -c.num, mode, got, err, want)
			}
		}
	}
	for mode := RoundHalfEven; mode <= RoundFloor; mode++ {
		if !mode.Valid() || mode.String() == "invalid" {
			t.Fatalf("mode %d", mode)
		}
	}
	if Rounding(0).Valid() || Rounding(8).Valid() || Rounding(0).String() != "invalid" {
		t.Fatal("an invalid mode is valid")
	}
}

func TestMulRateAndMulBPNeedARoundingModeAndARate(t *testing.T) {
	r := testRegistry(t)
	brl := func(n int64) Money { return money(t, r, n, "BRL") }
	rate, err := ParseRate("0.0725")
	if err != nil {
		t.Fatal(err)
	}
	// 7.25% of 199.99 is 14.499275.
	if got, err := brl(19999).MulRate(rate, RoundHalfEven); err != nil || got != brl(1450) {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := brl(19999).MulBP(725, RoundDown); err != nil || got != brl(1449) {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := brl(-19999).MulBP(725, RoundFloor); err != nil || got != brl(-1450) {
		t.Fatalf("got %v, %v", got, err)
	}
	// The product is exact before the one rounding: no intermediate overflows.
	fx, _ := ParseRate("0.000000000000000001")
	if got, err := brl(math.MaxInt64).MulRate(fx, RoundDown); err != nil || got != brl(9) {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := brl(1).MulRate(rate, 0); !errors.Is(err, ErrInvalidRounding) {
		t.Fatalf("no mode: got %v", err)
	}
	if _, err := brl(1).MulBP(1, Rounding(99)); !errors.Is(err, ErrInvalidRounding) {
		t.Fatalf("bad mode: got %v", err)
	}
	if _, err := brl(1).MulRate(Rate{}, RoundHalfEven); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("zero rate: got %v", err)
	}
	if _, err := NewRate(1, 0); !errors.Is(err, ErrInvalidRate) {
		t.Fatalf("zero denominator: got %v", err)
	}
	big, _ := NewRate(math.MaxInt64, 1)
	if _, err := brl(2).MulRate(big, RoundHalfEven); !errors.Is(err, ErrOverflow) {
		t.Fatalf("overflow: got %v", err)
	}
	if rate.String() != "725/10000" || (Rate{}).String() != "(no rate)" {
		t.Fatalf("got %q", rate.String())
	}
}

func TestParseRateReadsOnlyCanonicalDecimals(t *testing.T) {
	for in, want := range map[string]string{
		"0.0725": "725/10000", "5.4321": "54321/10000", "-1": "-1/1", "0": "0/1", "1.000000000000000001": "1000000000000000001/1000000000000000000",
	} {
		got, err := ParseRate(in)
		if err != nil || got.String() != want {
			t.Fatalf("%q: got %v (%v), want %s", in, got, err, want)
		}
	}
	for in, want := range map[string]error{
		"": ErrInvalidDecimal, "1e-2": ErrInvalidDecimal, ".5": ErrInvalidDecimal, "+1": ErrInvalidDecimal, "0,07": ErrInvalidDecimal, "00.1": ErrInvalidDecimal,
		"0.0000000000000000001": ErrPrecision, "100000000000000000000000000000000000000": ErrOverflow,
	} {
		if _, err := ParseRate(in); !errors.Is(err, want) {
			t.Fatalf("%q: got %v, want %v", in, err, want)
		}
	}
}

func TestRoundToCashUsesTheIncrementOfTheCurrency(t *testing.T) {
	r := testRegistry(t)
	cases := []struct {
		code     string
		in, want int64
		mode     Rounding
	}{
		{"CHF", 102, 100, RoundHalfEven},
		{"CHF", 103, 105, RoundHalfEven},
		{"CHF", -103, -105, RoundHalfEven},
		{"CHF", 101, 105, RoundUp},
		{"CHF", 109, 105, RoundDown},
		{"BRL", 101, 101, RoundUp},
	}
	for _, c := range cases {
		got, err := money(t, r, c.in, c.code).RoundToCash(c.mode)
		if err != nil || got != money(t, r, c.want, c.code) {
			t.Fatalf("%s %d %s: got %v (%v), want %d", c.code, c.in, c.mode, got, err, c.want)
		}
	}
	if _, err := money(t, r, 1, "CHF").RoundToCash(0); !errors.Is(err, ErrInvalidRounding) {
		t.Fatalf("got %v", err)
	}
	if _, err := money(t, r, math.MaxInt64, "CHF").RoundToCash(RoundUp); !errors.Is(err, ErrOverflow) {
		t.Fatalf("got %v", err)
	}
}

func TestAllocateSendsTheRemainderWhereThePolicySays(t *testing.T) {
	r := testRegistry(t)
	cases := []struct {
		name   string
		amount int64
		ratios []int64
		policy Remainder
		want   []int64
	}{
		{"three equal parts, in order", 100, []int64{1, 1, 1}, RemainderInOrder(), []int64{34, 33, 33}},
		{"three equal parts, to the last", 100, []int64{1, 1, 1}, RemainderToPart(2), []int64{33, 33, 34}},
		{"two units left, in order", 101, []int64{1, 1, 1}, RemainderInOrder(), []int64{34, 34, 33}},
		{"two units left, to the first", 101, []int64{1, 1, 1}, RemainderToPart(0), []int64{35, 33, 33}},
		{"a negative amount, in order", -100, []int64{1, 1, 1}, RemainderInOrder(), []int64{-34, -33, -33}},
		{"a negative amount, to the last", -100, []int64{1, 1, 1}, RemainderToPart(2), []int64{-33, -33, -34}},
		{"a zero ratio never takes remainder", 100, []int64{0, 1, 1, 1}, RemainderInOrder(), []int64{0, 34, 33, 33}},
		{"a zero ratio in the middle", 5, []int64{3, 0, 3}, RemainderInOrder(), []int64{3, 0, 2}},
		// 70/30 of 0.05: exact shares 3.5 and 1.5, truncated to 3 and 1, one unit left; both lost .5: the tie goes in order.
		{"largest remainder, a tie in order", 5, []int64{70, 30}, RemainderLargest(), []int64{4, 1}},
		// 1/1/2 of 10: 2.5, 2.5, 5: one unit left, to the first of the two that lost .5.
		{"largest remainder skips the exact part", 10, []int64{2, 1, 1}, RemainderLargest(), []int64{5, 3, 2}},
		// 50/33/17 of 99: 49.5, 32.67, 16.83: one unit left, to the part that lost .83.
		{"largest remainder, not the first", 99, []int64{50, 33, 17}, RemainderLargest(), []int64{49, 33, 17}},
		{"largest remainder on a negative amount", -99, []int64{50, 33, 17}, RemainderLargest(), []int64{-49, -33, -17}},
		{"in order on the same shares", 99, []int64{50, 33, 17}, RemainderInOrder(), []int64{50, 33, 16}},
		{"less than one unit per part", 2, []int64{1, 1, 1}, RemainderInOrder(), []int64{1, 1, 0}},
		{"zero", 0, []int64{1, 2}, RemainderLargest(), []int64{0, 0}},
		{"one part takes everything", 7, []int64{9}, RemainderToPart(0), []int64{7}},
		{"huge ratios do not overflow", 100, []int64{math.MaxInt64, math.MaxInt64}, RemainderInOrder(), []int64{50, 50}},
		{"the whole range", math.MaxInt64, []int64{1, 1}, RemainderInOrder(), []int64{math.MaxInt64/2 + 1, math.MaxInt64 / 2}},
		{"the lowest amount", math.MinInt64, []int64{1, 1, 1}, RemainderToPart(1), []int64{math.MinInt64 / 3, math.MinInt64/3 - 2, math.MinInt64 / 3}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parts, err := money(t, r, c.amount, "BRL").Allocate(c.ratios, c.policy)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]int64, len(parts))
			var sum int64
			for i, p := range parts {
				got[i] = p.Minor()
				sum += p.Minor()
				if p.Currency().Code() != "BRL" {
					t.Fatalf("part %d is %v", i, p)
				}
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			}
			if sum != c.amount {
				t.Fatalf("the parts add up to %d, not %d", sum, c.amount)
			}
		})
	}
}

func TestAllocateRefusesWhatItCannotDivide(t *testing.T) {
	r := testRegistry(t)
	m := money(t, r, 100, "BRL")
	cases := []struct {
		name   string
		ratios []int64
		policy Remainder
		err    error
	}{
		{"no policy", []int64{1, 1}, Remainder{}, ErrInvalidRemainder},
		{"the remainder to a part that does not exist", []int64{1, 1}, RemainderToPart(2), ErrInvalidRemainder},
		{"the remainder to a negative index", []int64{1, 1}, RemainderToPart(-1), ErrInvalidRemainder},
		{"the remainder to a part of ratio zero", []int64{1, 0}, RemainderToPart(1), ErrInvalidRemainder},
		{"no ratios", nil, RemainderInOrder(), ErrInvalidRatio},
		{"a negative ratio", []int64{2, -1}, RemainderInOrder(), ErrInvalidRatio},
		{"every ratio zero", []int64{0, 0}, RemainderInOrder(), ErrInvalidRatio},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := m.Allocate(c.ratios, c.policy); !errors.Is(err, c.err) {
				t.Fatalf("got %v, want %v", err, c.err)
			}
		})
	}
	for _, n := range []int{0, -1} {
		if _, err := m.Split(n, RemainderInOrder()); !errors.Is(err, ErrInvalidRatio) {
			t.Fatalf("split %d: got %v", n, err)
		}
	}
	if _, err := m.Split(3, Remainder{}); !errors.Is(err, ErrInvalidRemainder) {
		t.Fatalf("split with no policy: got %v", err)
	}
}

func TestSplitDividesIntoPartsThatAddUp(t *testing.T) {
	r := testRegistry(t)
	parts, err := money(t, r, 1000, "JPY").Split(3, RemainderToPart(0))
	if err != nil || len(parts) != 3 || parts[0].Minor() != 334 || parts[1].Minor() != 333 || parts[2].Minor() != 333 {
		t.Fatalf("got %v, %v", parts, err)
	}
}

// The property the package exists for: however an amount is divided, the parts
// add up to it, each part stays between zero and the amount, a part of ratio
// zero gets nothing, and no part moves more than one unit from its exact share
// unless the policy names one part for the whole remainder.
func TestAllocatedPartsAlwaysAddUpToTheTotal(t *testing.T) {
	r := testRegistry(t)
	rng := rand.New(rand.NewPCG(1, 2))
	amounts := []int64{0, 1, -1, 2, 99, -99, 100, 12345, -98765, math.MaxInt64, math.MinInt64, math.MaxInt64 - 1, math.MinInt64 + 1}
	for i := 0; i < 20000; i++ {
		amount := amounts[rng.IntN(len(amounts))]
		if rng.IntN(2) == 0 {
			amount = rng.Int64() >> rng.IntN(63)
			if rng.IntN(2) == 0 {
				amount = -amount
			}
		}
		ratios := make([]int64, 1+rng.IntN(8))
		positive := -1
		for j := range ratios {
			switch rng.IntN(4) {
			case 0:
				ratios[j] = 0
			case 1:
				ratios[j] = rng.Int64()
			default:
				ratios[j] = rng.Int64N(100) + 1
			}
			if ratios[j] > 0 {
				positive = j
			}
		}
		if positive < 0 {
			ratios[0], positive = 1, 0
		}
		for _, policy := range []Remainder{RemainderInOrder(), RemainderLargest(), RemainderToPart(positive)} {
			m := money(t, r, amount, "BRL")
			parts, err := m.Allocate(ratios, policy)
			if err != nil {
				t.Fatalf("%d by %v: %v", amount, ratios, err)
			}
			sum := money(t, r, 0, "BRL")
			for j, p := range parts {
				if ratios[j] == 0 && p.Minor() != 0 {
					t.Fatalf("%d by %v: part %d of ratio zero got %v", amount, ratios, j, p)
				}
				if (amount >= 0 && (p.Minor() < 0 || p.Minor() > amount)) || (amount < 0 && (p.Minor() > 0 || p.Minor() < amount)) {
					t.Fatalf("%d by %v: part %d is %v", amount, ratios, j, p)
				}
				if sum, err = sum.Add(p); err != nil {
					t.Fatalf("%d by %v: %v", amount, ratios, err)
				}
			}
			if sum != m {
				t.Fatalf("%d by %v (%v): the parts add up to %v", amount, ratios, policy, sum)
			}
			again, _ := m.Allocate(ratios, policy)
			for j := range parts {
				if parts[j] != again[j] {
					t.Fatalf("%d by %v: not deterministic", amount, ratios)
				}
			}
		}
	}
}

func TestMoneyTravelsAsAmountMinorAndCurrency(t *testing.T) {
	r := testRegistry(t)
	m := money(t, r, -123450, "BRL")
	byValue, err := json.Marshal(m)
	if err != nil || string(byValue) != `{"amountMinor":-123450,"currency":"BRL"}` {
		t.Fatalf("got %s, %v", byValue, err)
	}
	byPointer, err := json.Marshal(&m)
	if err != nil || string(byPointer) != string(byValue) {
		t.Fatalf("a pointer encodes as %s", byPointer)
	}
	inStruct, err := json.Marshal(struct {
		Total Money  `json:"total"`
		Ptr   *Money `json:"ptr"`
	}{m, &m})
	if err != nil || string(inStruct) != `{"total":`+string(byValue)+`,"ptr":`+string(byValue)+`}` {
		t.Fatalf("got %s, %v", inStruct, err)
	}

	var w Wire
	if err := json.Unmarshal(byValue, &w); err != nil {
		t.Fatal(err)
	}
	back, err := r.FromWire(w)
	if err != nil || back != m {
		t.Fatalf("got %v, %v", back, err)
	}
	if minor, code := m.Columns(); minor != -123450 || code != "BRL" {
		t.Fatalf("columns: %d %q", minor, code)
	}
	if minor, code := (Money{}).Columns(); minor != 0 || code != "" {
		t.Fatalf("columns of zero: %d %q", minor, code)
	}
}

func TestDecodingMoneyAlwaysGoesThroughTheRegistry(t *testing.T) {
	r := testRegistry(t)
	var m Money
	if err := json.Unmarshal([]byte(`{"amountMinor":1,"currency":"BRL"}`), &m); !errors.Is(err, ErrNeedsRegistry) {
		t.Fatalf("got %v, want ErrNeedsRegistry", err)
	}
	var in struct{ Total Money }
	if err := json.Unmarshal([]byte(`{"Total":{"amountMinor":1,"currency":"BRL"}}`), &in); !errors.Is(err, ErrNeedsRegistry) {
		t.Fatalf("a field: got %v, want ErrNeedsRegistry", err)
	}
	cases := []struct {
		name string
		w    Wire
		err  error
	}{
		{"an unknown currency", Wire{1, "EUR"}, ErrUnknownCurrency},
		{"a lower-case code", Wire{1, "brl"}, ErrUnknownCurrency},
		{"no currency", Wire{1, ""}, ErrUnknownCurrency},
		{"above 2^53-1", Wire{MaxWireMinor + 1, "BRL"}, ErrOutOfRange},
		{"below -(2^53-1)", Wire{-MaxWireMinor - 1, "BRL"}, ErrOutOfRange},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := r.FromWire(c.w); !errors.Is(err, c.err) {
				t.Fatalf("got %v, want %v", err, c.err)
			}
		})
	}
	for _, minor := range []int64{MaxWireMinor, -MaxWireMinor} {
		if got, err := r.FromWire(Wire{minor, "BRL"}); err != nil || got.Minor() != minor {
			t.Fatalf("%d: got %v, %v", minor, got, err)
		}
	}
	// The same bound on the way out.
	if _, err := json.Marshal(money(t, r, MaxWireMinor+1, "BRL")); !errors.Is(err, ErrOutOfRange) {
		t.Fatalf("got %v, want ErrOutOfRange", err)
	}
	// JSON numbers that are not integers never become an amount.
	for _, raw := range []string{`{"amountMinor":1.5,"currency":"BRL"}`, `{"amountMinor":"1","currency":"BRL"}`, `{"amountMinor":1e30,"currency":"BRL"}`} {
		var w Wire
		if err := json.Unmarshal([]byte(raw), &w); err == nil {
			t.Fatalf("%s decoded to %+v", raw, w)
		}
	}
}

// Parsing never panics, and whatever it accepts it writes back the same.
func FuzzCurrencyParse(f *testing.F) {
	for _, s := range []string{"1234.56", "-0.5", "0", "1.", ".5", "1e3", "+1", "00", "-", "92233720368547758.08", "1.005", " 1", "１"} {
		f.Add(s, uint8(2))
	}
	infos := make([]CurrencyInfo, MaxMinorUnits+1)
	for i := range infos {
		infos[i] = CurrencyInfo{Code: "AA" + string(rune('A'+i)), MinorUnits: i, DisplayDigits: -1}
	}
	r, err := NewRegistry(infos)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, s string, scale uint8) {
		cur, err := r.Currency(infos[int(scale)%len(infos)].Code)
		if err != nil {
			t.Fatal(err)
		}
		m, err := cur.Parse(s)
		if err != nil {
			if !errors.Is(err, ErrInvalidDecimal) && !errors.Is(err, ErrPrecision) && !errors.Is(err, ErrOverflow) {
				t.Fatalf("%q: unexpected error %v", s, err)
			}
			return
		}
		d, err := m.Decimal()
		if err != nil {
			t.Fatal(err)
		}
		back, err := cur.Parse(d)
		if err != nil || back != m {
			t.Fatalf("%q parsed to %v, whose decimal %q parses to %v (%v)", s, m, d, back, err)
		}
		// What it accepts is canonical up to the fraction digits it may omit.
		if len(s) > len(d) {
			t.Fatalf("%q is longer than its canonical form %q", s, d)
		}
	})
}

// A rate never panics, and what it accepts is the exact fraction of its digits.
func FuzzParseRate(f *testing.F) {
	for _, s := range []string{"0.0725", "-1", "5.4321", "1e-2", "", "0.0000000000000000001", "007"} {
		f.Add(s)
	}
	r, err := NewRegistry([]CurrencyInfo{{Code: "BRL", MinorUnits: 2, DisplayDigits: -1}})
	if err != nil {
		f.Fatal(err)
	}
	one, _ := r.Money(1, "BRL")
	f.Fuzz(func(t *testing.T, s string) {
		rate, err := ParseRate(s)
		if err != nil {
			if !errors.Is(err, ErrInvalidDecimal) && !errors.Is(err, ErrPrecision) && !errors.Is(err, ErrOverflow) {
				t.Fatalf("%q: unexpected error %v", s, err)
			}
			return
		}
		if _, err := one.MulRate(rate, RoundHalfEven); err != nil && !errors.Is(err, ErrOverflow) {
			t.Fatalf("%q: %v", s, err)
		}
	})
}
