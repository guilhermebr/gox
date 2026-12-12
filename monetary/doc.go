// Package monetary holds money as integers and makes every loss of precision
// a decision of the caller.
//
// Money is the type for the money of a product: an int64 of the currency's
// minor units and the currency, as an immutable value comparable with ==. The
// currencies come from a Registry the application builds from its own table,
// so an unknown code never becomes Money. Arithmetic is checked for overflow;
// an operation that could lose precision takes a Rounding mode (MulRate,
// MulBP, RoundToCash) and a division into parts takes a Remainder policy
// (Allocate, Split) or returns what is left (QuoRem). Nothing takes a float.
// The zero Money has no currency and every operation with it is an error.
//
//	reg, _ := monetary.NewRegistry([]monetary.CurrencyInfo{{Code: "BRL", MinorUnits: 2, DisplayDigits: -1}})
//	total, _ := reg.Parse("100.00", "BRL")
//	parts, _ := total.Split(3, monetary.RemainderToPart(0)) // 33.34, 33.33, 33.33
//
// On the wire Money is {"amountMinor": 10000, "currency": "BRL"}; decode into
// Wire and call Registry.FromWire. In a row it is the pair (bigint, char(3)):
// Money.Columns writes it and Registry.Money reads it.
//
// Monetary is the high-precision layer over big.Int, for assets an int64 does
// not hold (wei, satoshi at scale).
//
// The package formats nothing for people: String is for logs.
package monetary
