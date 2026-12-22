# Domain types: unions, enums, PATCH, jsonb, money

Go has no sum types, no enums and one "absent" value. These are the conventions that close the gap; the linter preset `gox new` writes (`.golangci.yml`: `exhaustive`, `gochecksumtype`) is what enforces them.

## Unions and enums in domain code

A union is a sealed interface: an unexported marker method, so only its package can add a variant, and `//sumtype:decl`, so `gochecksumtype` requires every type switch to name every variant.

```go
// Payment is how an order is paid.
//
//sumtype:decl
type Payment interface{ payment() }

type Card struct{ Last4 string }
type BankTransfer struct{ IBAN string }

func (Card) payment()         {}
func (BankTransfer) payment() {}

func describe(p Payment) string {
	switch p := p.(type) { // no default: a third variant fails lint here
	case Card:
		return "card " + p.Last4
	case BankTransfer:
		return "transfer " + p.IBAN
	}
	panic("unreachable")
}
```

An enum is a named string type with a constant per member; it is its own JSON and SQL representation. Keep one `Valid` method next to the constants and call it where a value enters the program (decode, scan); `exhaustive` covers every switch, that one included, so a new member cannot be forgotten.

```go
type Status string

const (
	StatusOpen   Status = "open"
	StatusClosed Status = "closed"
)

func (s Status) Valid() bool {
	switch s {
	case StatusOpen, StatusClosed:
		return true
	}
	return false
}
```

Both linters treat a `default` clause as "handled": leave it off wherever a new member should break the build. There is no enum generator: an enum is the six lines above.

## PATCH and sparse JSON: opt.Field

`opt.Field[T]` (`github.com/guilhermebr/gox/pkg/opt`) is missing, null or a value; the zero value is missing. JSON: tag fields `json:"note,omitzero"`; an absent key stays missing, `null` is null. It is a `sql.Scanner` and `driver.Valuer` (NULL <-> null) for what database/sql converts: scalars, `time.Time`, `[]byte`, a T that scans or values itself. A `Field` of a slice, map or plain struct is an error as a query argument and as a scan target: pass `f.Ptr()`, scan into a `*T` and wrap it with `opt.FromPtr`. `opt.Put` is not affected. `Get`, `Or`, `Ptr`, `Apply(&dst)`, `ApplyPtr(&dst)`; `opt.Value(v)`, `opt.Null[T]()`, `opt.FromPtr(p)`. For the optional types a code generator emits (a `Get() (T, bool)` method, plus `IsSet()`/`IsNull()` for a nullable one, as ogen's `OptT` and `OptNilT` have): `opt.From(o)`, `opt.FromNil(o)`, `f.To(&resp.X)`, `f.ToNil(&resp.X)`.

```go
var set opt.Set
opt.Put(&set, "note", in.Note)                           // missing: no column; null: note = NULL
opt.Put(&set, "amount_cents", in.AmountCents)
set.Add("updated_at", time.Now())                        // always written
if set.Empty() { return current, nil }
assignments, args := set.SQL(1)                         // "note = $1, updated_at = $2" and their values

var merge opt.Merge                                      // a jsonb column: merge, never replace
opt.PutKey(&merge, "method", in.Method)                  // null removes the key
expr, args, err := merge.SQL("shipping", 1)              // (COALESCE(shipping, '{}'::jsonb) || $1::jsonb) - $2::text[]
```

`Set` takes unqualified column names (`note`, not `orders.note`: PostgreSQL refuses a table name on the left of SET) and panics on anything else; `Merge.SQL` accepts a qualified one. `Merge` is one level deep: a key holding an object is replaced whole. Putting the same key twice keeps the last one that was sent.

## Postgres: typed jsonb

`postgres.JSONB[T]` is a json/jsonb column as a T: `Scan`/`Value`, `Valid` false for SQL NULL, `postgres.JSONBOf(v)` to write. Works in `Scan`, `pgx.RowToStructByName` and as an argument (`shipping @> $1`). Keys T has no field for are dropped on the next write: give T every field, or update the column with `opt.Merge`.

## Money

`monetary.Money` is an int64 of the currency's minor units plus the currency: build it from a `monetary.Registry` the application fills from its own table (`reg.Parse("100.00", "BRL")`, `reg.Money(minor, code)` for a row), so an unknown code never becomes money. Arithmetic returns an error instead of overflowing (`Add`, `Sub`, `Mul`), and anything that could lose precision takes a `Rounding` mode or a `Remainder` policy (`MulRate`, `MulBP`, `Split`, `Allocate`). In a row it is the pair (bigint, char(3)) written by `Money.Columns`; on the wire it is `{"amountMinor": 10000, "currency": "BRL"}`, decoded into `monetary.Wire` and checked by `Registry.FromWire`. `monetary.Monetary` (big.Int with an asset) is for precisions an int64 does not hold. Never float64.
