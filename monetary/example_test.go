package monetary

import (
	"encoding/json"
	"fmt"
)

// One registry per process, built from the table of currencies the
// application owns.
func exampleRegistry() *Registry {
	r, err := NewRegistry([]CurrencyInfo{
		{Code: "BRL", MinorUnits: 2, DisplayDigits: -1},
		{Code: "JPY", MinorUnits: 0, DisplayDigits: -1},
	})
	if err != nil {
		panic(err)
	}
	return r
}

func ExampleMoney_Allocate() {
	r := exampleRegistry()
	total, _ := r.Parse("100.00", "BRL")

	// Three instalments; the centavo that does not divide goes to the first.
	parts, _ := total.Split(3, RemainderToPart(0))
	fmt.Println(parts)

	// 70/30 between two parties, by the largest remainder.
	shares, _ := total.Allocate([]int64{70, 30}, RemainderLargest())
	fmt.Println(shares)
	// Output:
	// [BRL 33.34 BRL 33.33 BRL 33.33]
	// [BRL 70.00 BRL 30.00]
}

func ExampleMoney_MulRate() {
	r := exampleRegistry()
	price, _ := r.Parse("199.99", "BRL")
	rate, _ := ParseRate("0.0725")

	tax, _ := price.MulRate(rate, RoundHalfEven)
	fmt.Println(tax)

	_, err := price.MulRate(rate, 0)
	fmt.Println(err)
	// Output:
	// BRL 14.50
	// mul rate: monetary: a rounding mode is required
}

func ExampleRegistry_FromWire() {
	r := exampleRegistry()
	var in struct {
		Total Wire `json:"total"`
	}
	_ = json.Unmarshal([]byte(`{"total":{"amountMinor":1500,"currency":"JPY"}}`), &in)
	total, err := r.FromWire(in.Total)
	fmt.Println(total, err)

	out, _ := json.Marshal(struct {
		Total Money `json:"total"`
	}{total})
	fmt.Println(string(out))
	// Output:
	// JPY 1500 <nil>
	// {"total":{"amountMinor":1500,"currency":"JPY"}}
}

func ExampleRegistry_Money() {
	r := exampleRegistry()
	// A row stores (amount_minor bigint, currency char(3)).
	m, _ := r.Money(123450, "BRL")
	minor, code := m.Columns()
	fmt.Println(m, minor, code)

	_, err := r.Money(1, "EUR")
	fmt.Println(err)
	// Output:
	// BRL 1234.50 123450 BRL
	// monetary: unknown currency: "EUR"
}
