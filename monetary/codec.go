package monetary

import (
	"encoding/json"
	"fmt"
)

// MaxWireMinor is the largest amount, in minor units, that travels in JSON:
// 2^53-1, the largest integer every JSON reader keeps exact. Amounts beyond it
// (or below its negative) are refused on both sides of the wire.
const MaxWireMinor = 1<<53 - 1

// Wire is Money as it travels in a contract: the minor units as a JSON number
// and the currency code. It is the type to decode into; Registry.FromWire
// turns it into Money and refuses what the Registry does not know.
type Wire struct {
	AmountMinor int64  `json:"amountMinor"`
	Currency    string `json:"currency"`
}

// Wire returns m as it travels in a contract. The zero Money and an amount
// beyond MaxWireMinor are errors.
func (m Money) Wire() (Wire, error) {
	if m.cur == nil {
		return Wire{}, ErrNoCurrency
	}
	if m.minor > MaxWireMinor || m.minor < -MaxWireMinor {
		return Wire{}, fmt.Errorf("%w: %s", ErrOutOfRange, m)
	}
	return Wire{AmountMinor: m.minor, Currency: m.cur.code}, nil
}

// FromWire returns the Money a decoded Wire names: the code must be in the
// Registry and the amount within MaxWireMinor.
func (r *Registry) FromWire(w Wire) (Money, error) {
	if w.AmountMinor > MaxWireMinor || w.AmountMinor < -MaxWireMinor {
		return Money{}, fmt.Errorf("%w: %d %s", ErrOutOfRange, w.AmountMinor, w.Currency)
	}
	return r.Money(w.AmountMinor, w.Currency)
}

// MarshalJSON encodes m as {"amountMinor": 123450, "currency": "BRL"}. It has
// a value receiver, so a Money and a *Money encode the same. The zero Money
// and an amount beyond MaxWireMinor are errors: neither is a value a reader
// could take.
func (m Money) MarshalJSON() ([]byte, error) {
	w, err := m.Wire()
	if err != nil {
		return nil, err
	}
	return json.Marshal(w)
}

// UnmarshalJSON always fails with ErrNeedsRegistry. A Money is never decoded
// on its own, because only a Registry knows which currencies exist: decode
// into a Wire and call Registry.FromWire. Without this method a Money field
// would decode silently to the zero Money.
func (m *Money) UnmarshalJSON([]byte) error { return ErrNeedsRegistry }
