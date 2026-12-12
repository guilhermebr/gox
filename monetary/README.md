# monetary

Money as integers, with every loss of precision decided by the caller. Standard library only.

- **`Money`**: an `int64` of minor units and its currency. An immutable value, comparable with `==`, with no exported
  fields. The zero `Money` has no currency and every operation with it returns `ErrNoCurrency`: there is no default
  currency.
- **`Registry`**: the currencies of the process (storage scale, display digits, cash increment), built by the
  application from its own table. An unknown code never becomes `Money`.
- **Checked arithmetic**: `Add`, `Sub`, `Neg` and `Mul` return `ErrOverflow` instead of wrapping.
- **Rounding is an argument**: `MulRate`, `MulBP` and `RoundToCash` take a `Rounding` mode; the zero mode is refused.
- **The remainder is an argument**: `Allocate` and `Split` take a `Remainder` policy and their parts always add up to
  the total; `QuoRem` returns what division leaves.
- **Nothing takes a float.** Amounts come from minor units or a canonical decimal string (`"1234.56"`); rates from
  `NewRate(num, den)` or `ParseRate("0.0725")`.
- **`Monetary`**: the high-precision layer over `big.Int` for assets an `int64` does not hold.

The package formats nothing for people (no symbols, locale or grouping): `String()` is for logs.

## Install

```bash
go get github.com/guilhermebr/gox/monetary
```

## Money

```go
reg, err := monetary.NewRegistry([]monetary.CurrencyInfo{
    {Code: "BRL", MinorUnits: 2, DisplayDigits: -1},
    {Code: "JPY", MinorUnits: 0, DisplayDigits: -1},
    {Code: "CHF", MinorUnits: 2, DisplayDigits: -1, CashIncrement: 5},
})

price, err := reg.Parse("199.99", "BRL") // BRL 199.99
fee, err := reg.Money(250, "BRL")        // from minor units: BRL 2.50
total, err := price.Add(fee)             // ErrCurrencyMismatch across currencies, ErrOverflow beyond int64

rate, err := monetary.ParseRate("0.0725")
tax, err := price.MulRate(rate, monetary.RoundHalfEven) // BRL 14.50
tax, err = price.MulBP(725, monetary.RoundDown)         // BRL 14.49
```

Rounding modes: `RoundHalfEven`, `RoundHalfUp`, `RoundHalfDown`, `RoundUp`, `RoundDown`, `RoundCeiling`, `RoundFloor`.

### Dividing

```go
hundred, _ := reg.Parse("100.00", "BRL")

parts, _ := hundred.Split(3, monetary.RemainderToPart(0))               // 33.34 33.33 33.33
parts, _ = hundred.Allocate([]int64{70, 30}, monetary.RemainderLargest()) // 70.00 30.00
quo, rem, _ := hundred.QuoRem(3)                                        // 33.33 and 0.01
```

| Policy | Where the remainder goes |
| --- | --- |
| `RemainderToPart(i)` | all of it to the part at `i` |
| `RemainderInOrder()` | one minor unit to each part, in the order of the list |
| `RemainderLargest()` | one minor unit to each part by what truncation took from it, largest first; ties in the order of the list |

A part with ratio zero gets zero and never receives remainder. The same input always gives the same parts.

### JSON

`Money` encodes as `{"amountMinor": 19999, "currency": "BRL"}`, the same by value and by pointer. Amounts beyond
`MaxWireMinor` (2^53-1) are refused in both directions. Decoding goes through the registry:

```go
var in struct {
    Total monetary.Wire `json:"total"`
}
if err := json.Unmarshal(body, &in); err != nil { ... }
total, err := reg.FromWire(in.Total) // ErrUnknownCurrency, ErrOutOfRange
```

Decoding straight into a `Money` fails with `ErrNeedsRegistry`, so a field is never left silently empty.

### PostgreSQL (pgx, sqlc)

A `Money` is two columns, `<name>_minor bigint` and `currency char(3)`. sqlc generates an `int64` and a `string`; the
store maps them by hand, since a column override cannot bind two columns to one Go value:

```go
minor, code := m.Columns()                       // writing
m, err := reg.Money(row.TotalMinor, row.Currency) // reading: ErrUnknownCurrency for a code outside the registry
```

## Monetary (high precision)

```go
btc, _ := monetary.FindAssetByName("BTC")
a, _ := monetary.ParseMonetary(btc, "0.00123456")
b, _ := monetary.NewMonetary(btc, big.NewInt(1))
sum, _ := a.Add(b)                     // ErrAssetMismatch across assets (name and precision)
quo, rem, _ := sum.QuoRem(big.NewInt(3)) // nothing is dropped
```

It encodes as `{"asset": "BTC", "amount": "123457"}`; decoding looks the asset up by name among `WellKnownAssets()`
and never trusts a precision in the payload.

## Errors

Every error wraps one of the package's `Error` constants; compare with `errors.Is`.
