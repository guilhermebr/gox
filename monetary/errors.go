package monetary

// Error is the error type of this package; its values are comparable with
// errors.Is, also when wrapped with more context.
type Error string

// Error implements the error interface.
func (e Error) Error() string { return string(e) }

// Errors returned by this package. Operations wrap them with what was
// attempted, so compare with errors.Is.
const (
	// ErrNoCurrency is returned by an operation on the zero Money or the zero
	// Currency: a value that was never given a currency.
	ErrNoCurrency Error = "monetary: value has no currency"
	// ErrCurrencyMismatch is returned when two amounts of different currencies
	// (or of the same code from two registries) meet in one operation.
	ErrCurrencyMismatch Error = "monetary: currencies do not match"
	// ErrUnknownCurrency is returned when a code is not in the Registry.
	ErrUnknownCurrency Error = "monetary: unknown currency"
	// ErrInvalidCurrency is returned for a currency definition a Registry refuses.
	ErrInvalidCurrency Error = "monetary: invalid currency"
	// ErrOverflow is returned when a result does not fit the amount's range.
	ErrOverflow Error = "monetary: amount overflows"
	// ErrOutOfRange is returned for an amount beyond MaxWireMinor on the wire.
	ErrOutOfRange Error = "monetary: amount is out of the range of the wire format"
	// ErrInvalidDecimal is returned for a string that is not a canonical decimal.
	ErrInvalidDecimal Error = "monetary: not a canonical decimal"
	// ErrPrecision is returned for a decimal with more fraction digits than the
	// currency or asset holds. Nothing is truncated silently.
	ErrPrecision Error = "monetary: more fraction digits than the currency holds"
	// ErrInvalidRounding is returned when an operation that may lose precision
	// is not told how to round.
	ErrInvalidRounding Error = "monetary: a rounding mode is required"
	// ErrInvalidRemainder is returned when a division into parts is not told
	// where the remainder goes, or names a part that cannot take it.
	ErrInvalidRemainder Error = "monetary: a remainder policy is required"
	// ErrInvalidRatio is returned for ratios that are negative, empty or all zero.
	ErrInvalidRatio Error = "monetary: invalid ratios"
	// ErrInvalidRate is returned for the zero Rate or a rate with a zero denominator.
	ErrInvalidRate Error = "monetary: invalid rate"
	// ErrDivisionByZero is returned for a zero divisor.
	ErrDivisionByZero Error = "monetary: division by zero"
	// ErrNeedsRegistry is returned when a Money is decoded directly: only a
	// Registry knows which currencies exist.
	ErrNeedsRegistry Error = "monetary: Money is decoded through a Registry: decode into monetary.Wire and call Registry.FromWire"
	// ErrNilAmount is returned for a Monetary without an amount.
	ErrNilAmount Error = "monetary: amount is nil"
	// ErrAssetMismatch is returned when two Monetary values of different assets
	// meet in one operation.
	ErrAssetMismatch Error = "monetary: assets do not match"
	// ErrInvalidAsset is returned for an asset definition that is refused.
	ErrInvalidAsset Error = "monetary: invalid asset"
)
