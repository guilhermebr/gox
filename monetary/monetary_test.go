package monetary

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
)

func asset(t testing.TB, name string) Asset {
	t.Helper()
	a, ok := FindAssetByName(name)
	if !ok {
		t.Fatalf("no asset %s", name)
	}
	return a
}

func parsed(t testing.TB, name, decimal string) Monetary {
	t.Helper()
	m, err := ParseMonetary(asset(t, name), decimal)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNewAssetRefusesBadDefinitions(t *testing.T) {
	for _, c := range []struct {
		name      string
		precision int
	}{{"", 2}, {"X", -1}, {"X", MaxAssetPrecision + 1}} {
		if _, err := NewAsset(c.name, c.precision, "", ""); !errors.Is(err, ErrInvalidAsset) {
			t.Fatalf("%q %d: got %v", c.name, c.precision, err)
		}
	}
	a, err := NewAsset("XAU", 4, "oz", "commodity")
	if err != nil || a.Name() != "XAU" || a.Precision() != 4 || a.Symbol() != "oz" || a.Class() != "commodity" || a.String() != "XAU (oz)" || a.IsZero() {
		t.Fatalf("got %+v, %v", a, err)
	}
}

func TestWellKnownAssetsAreFoundAndCannotBeChanged(t *testing.T) {
	if a, ok := FindAssetByName("btc"); !ok || a.Name() != "BTC" || a.Precision() != 8 || a.Class() != ClassCryptocurrency {
		t.Fatalf("got %v, %v", a, ok)
	}
	if a, ok := FindAssetBySymbol("r$"); !ok || a.Name() != "BRL" {
		t.Fatalf("got %v, %v", a, ok)
	}
	if a, ok := FindAssetBySymbol("$"); !ok || a.Name() != "USD" {
		t.Fatalf("the shared symbol: got %v, %v", a, ok)
	}
	if _, ok := FindAssetByName("NOPE"); ok {
		t.Fatal("found an asset that does not exist")
	}
	list := WellKnownAssets()
	list[0] = Asset{}
	if a, _ := FindAssetByName("BRL"); a.Precision() != 2 || WellKnownAssets()[0].Name() != "BRL" {
		t.Fatal("a caller changed a well-known asset")
	}
}

func TestParseMonetaryIsExact(t *testing.T) {
	cases := []struct {
		asset, in, want string
		err             error
	}{
		{"USD", "100.50", "10050", nil},
		{"USD", "-25.00", "-2500", nil},
		{"USD", "123456789012345678901234567.89", "12345678901234567890123456789", nil},
		{"JPY", "1000", "1000", nil},
		{"ETH", "1.123456789012345678", "1123456789012345678", nil},
		{"BTC", "0.00000001", "1", nil},
		{"USD", "1.005", "", ErrPrecision},
		{"JPY", "1000.5", "", ErrPrecision},
		{"USD", "+3", "", ErrInvalidDecimal},
		{"USD", ".5", "", ErrInvalidDecimal},
		{"USD", "1.", "", ErrInvalidDecimal},
		{"USD", " 7.25 ", "", ErrInvalidDecimal},
		{"USD", "1e3", "", ErrInvalidDecimal},
		{"USD", "", "", ErrInvalidDecimal},
		{"USD", "1" + strings.Repeat("0", 78), "", ErrOverflow},
	}
	for _, c := range cases {
		t.Run(c.asset+" "+c.in, func(t *testing.T) {
			got, err := ParseMonetary(asset(t, c.asset), c.in)
			if c.err != nil {
				if !errors.Is(err, c.err) {
					t.Fatalf("got %v, want %v", err, c.err)
				}
				return
			}
			if err != nil || got.Amount().String() != c.want {
				t.Fatalf("got %v, %v", got, err)
			}
			d, _ := got.Decimal()
			if back, err := ParseMonetary(asset(t, c.asset), d); err != nil || !back.Equal(got) {
				t.Fatalf("%q did not parse back", d)
			}
		})
	}
	if _, err := ParseMonetary(Asset{}, "1"); !errors.Is(err, ErrInvalidAsset) {
		t.Fatalf("no asset: got %v", err)
	}
}

func TestMonetaryIsImmutable(t *testing.T) {
	n := big.NewInt(100)
	m, err := NewMonetary(asset(t, "USD"), n)
	if err != nil {
		t.Fatal(err)
	}
	n.SetInt64(999)        // the caller's integer is not the amount
	m.Amount().SetInt64(5) // nor is what Amount returns
	if got, _ := m.Int64(); got != 100 {
		t.Fatalf("the amount changed to %d", got)
	}
	sum, _ := m.Add(m)
	if got, _ := m.Int64(); got != 100 || sum.Amount().Int64() != 200 {
		t.Fatal("Add changed its receiver")
	}
	if _, err := NewMonetary(asset(t, "USD"), nil); !errors.Is(err, ErrNilAmount) {
		t.Fatalf("got %v", err)
	}
	if _, err := NewMonetary(Asset{}, n); !errors.Is(err, ErrInvalidAsset) {
		t.Fatalf("got %v", err)
	}
}

func TestMonetaryArithmetic(t *testing.T) {
	a, b := parsed(t, "USD", "100.50"), parsed(t, "USD", "50.25")
	if got, err := a.Add(b); err != nil || !got.Equal(parsed(t, "USD", "150.75")) {
		t.Fatalf("add: %v, %v", got, err)
	}
	if got, err := b.Sub(a); err != nil || !got.Equal(parsed(t, "USD", "-50.25")) {
		t.Fatalf("sub: %v, %v", got, err)
	}
	if got, err := a.Mul(big.NewInt(-2)); err != nil || !got.Equal(parsed(t, "USD", "-201.00")) {
		t.Fatalf("mul: %v, %v", got, err)
	}
	if got, err := a.Neg(); err != nil || got.Sign() != -1 {
		t.Fatalf("neg: %v, %v", got, err)
	}
	if c, err := a.Cmp(b); err != nil || c != 1 {
		t.Fatalf("cmp: %d, %v", c, err)
	}
	// Division returns what it leaves: 1.00 / 3 is 0.33 and 0.01 over.
	q, r, err := parsed(t, "USD", "1.00").QuoRem(big.NewInt(3))
	if err != nil || !q.Equal(parsed(t, "USD", "0.33")) || !r.Equal(parsed(t, "USD", "0.01")) {
		t.Fatalf("quorem: %v rem %v (%v)", q, r, err)
	}
	q, r, _ = parsed(t, "USD", "-1.00").QuoRem(big.NewInt(3))
	if !q.Equal(parsed(t, "USD", "-0.33")) || !r.Equal(parsed(t, "USD", "-0.01")) {
		t.Fatalf("negative quorem: %v rem %v", q, r)
	}
	if _, _, err := a.QuoRem(big.NewInt(0)); !errors.Is(err, ErrDivisionByZero) {
		t.Fatalf("got %v", err)
	}
	if a.String() != "USD 100.50" || parsed(t, "BTC", "-0.00000001").String() != "BTC -0.00000001" || parsed(t, "JPY", "7").String() != "JPY 7" {
		t.Fatalf("string: %s", a)
	}
	if !parsed(t, "USD", "0").IsZero() || a.IsZero() || !a.IsSet() || a.Asset().Name() != "USD" {
		t.Fatal("zero or set")
	}
	huge := parsed(t, "ETH", "100000000000")
	if _, ok := huge.Int64(); ok {
		t.Fatal("an amount beyond int64 fits")
	}
}

func TestMonetaryOfDifferentAssetsNeverMix(t *testing.T) {
	usd, brl := parsed(t, "USD", "1"), parsed(t, "BRL", "1")
	// The same name with another precision is another asset.
	odd, _ := NewAsset("USD", 3, "$", ClassCurrency)
	usd3, _ := ParseMonetary(odd, "1")
	for _, o := range []Monetary{brl, usd3} {
		if _, err := usd.Add(o); !errors.Is(err, ErrAssetMismatch) {
			t.Fatalf("add: got %v", err)
		}
		if _, err := usd.Sub(o); !errors.Is(err, ErrAssetMismatch) {
			t.Fatalf("sub: got %v", err)
		}
		if _, err := usd.Cmp(o); !errors.Is(err, ErrAssetMismatch) {
			t.Fatalf("cmp: got %v", err)
		}
		if usd.Equal(o) {
			t.Fatal("equal across assets")
		}
	}
}

func TestTheZeroMonetaryNeverPanics(t *testing.T) {
	var zero Monetary
	one := parsed(t, "USD", "1")
	ops := map[string]func() error{
		"add":        func() error { _, err := zero.Add(one); return err },
		"add to":     func() error { _, err := one.Add(zero); return err },
		"sub":        func() error { _, err := one.Sub(zero); return err },
		"mul":        func() error { _, err := zero.Mul(big.NewInt(2)); return err },
		"mul nil":    func() error { _, err := one.Mul(nil); return err },
		"quorem":     func() error { _, _, err := zero.QuoRem(big.NewInt(2)); return err },
		"quorem nil": func() error { _, _, err := one.QuoRem(nil); return err },
		"neg":        func() error { _, err := zero.Neg(); return err },
		"cmp":        func() error { _, err := zero.Cmp(one); return err },
		"decimal":    func() error { _, err := zero.Decimal(); return err },
		"marshal":    func() error { _, err := json.Marshal(zero); return err },
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, ErrNilAmount) {
			t.Errorf("%s: got %v, want ErrNilAmount", name, err)
		}
	}
	if zero.IsSet() || zero.IsZero() || zero.Sign() != 0 || zero.Amount() != nil || zero.String() != "(no amount)" || !zero.Equal(Monetary{}) || zero.Equal(one) {
		t.Fatal("the zero Monetary looks like an amount")
	}
	if _, ok := zero.Int64(); ok {
		t.Fatal("the zero Monetary has an int64")
	}
}

func TestMonetaryJSONIsTheSameByValueAndByPointer(t *testing.T) {
	m := parsed(t, "BTC", "-0.00123456")
	byValue, err := json.Marshal(m)
	if err != nil || string(byValue) != `{"asset":"BTC","amount":"-123456"}` {
		t.Fatalf("got %s, %v", byValue, err)
	}
	byPointer, _ := json.Marshal(&m)
	inStruct, _ := json.Marshal(struct{ M Monetary }{m})
	if string(byPointer) != string(byValue) || string(inStruct) != `{"M":`+string(byValue)+`}` {
		t.Fatalf("got %s and %s", byPointer, inStruct)
	}
	var back Monetary
	if err := json.Unmarshal(byValue, &back); err != nil || !back.Equal(m) {
		t.Fatalf("got %v, %v", back, err)
	}
}

func TestMonetaryJSONNeverTrustsThePayload(t *testing.T) {
	cases := map[string]error{
		// The old format carried the precision; it is not read any more.
		`{"asset":{"asset":"USD","precision":9},"amount":"1"}`:        nil,
		`{"asset":"XXX","amount":"1"}`:                                ErrInvalidAsset,
		`{"asset":"usd","amount":"1"}`:                                ErrInvalidAsset,
		`{"asset":"USD","amount":""}`:                                 ErrInvalidDecimal,
		`{"asset":"USD","amount":"1.5"}`:                              ErrInvalidDecimal,
		`{"asset":"USD","amount":"+1"}`:                               ErrInvalidDecimal,
		`{"asset":"USD","amount":"0x10"}`:                             ErrInvalidDecimal,
		`{"asset":"USD","amount":"1_000"}`:                            ErrInvalidDecimal,
		`{"asset":"USD","amount":"1` + strings.Repeat("0", 80) + `"}`: ErrOverflow,
	}
	for raw, want := range cases {
		var m Monetary
		err := json.Unmarshal([]byte(raw), &m)
		if err == nil || (want != nil && !errors.Is(err, want)) {
			t.Errorf("%s: got %v, want %v", raw, err, want)
		}
		if m.IsSet() {
			t.Errorf("%s: a refused payload left an amount", raw)
		}
	}
}

func FuzzParseMonetary(f *testing.F) {
	for _, s := range []string{"100.50", "-0.00000001", "1e3", ".", "-", "007", "1.123456789012345678"} {
		f.Add(s, uint8(0))
	}
	assets := WellKnownAssets()
	f.Fuzz(func(t *testing.T, s string, pick uint8) {
		a := assets[int(pick)%len(assets)]
		m, err := ParseMonetary(a, s)
		if err != nil {
			if !errors.Is(err, ErrInvalidDecimal) && !errors.Is(err, ErrPrecision) && !errors.Is(err, ErrOverflow) {
				t.Fatalf("%q: unexpected error %v", s, err)
			}
			return
		}
		d, _ := m.Decimal()
		back, err := ParseMonetary(a, d)
		if err != nil || !back.Equal(m) {
			t.Fatalf("%q parsed to %v, whose decimal %q parses to %v (%v)", s, m, d, back, err)
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var fromJSON Monetary
		if err := json.Unmarshal(raw, &fromJSON); err != nil || !fromJSON.Equal(m) {
			t.Fatalf("%s decoded to %v (%v)", raw, fromJSON, err)
		}
	})
}
