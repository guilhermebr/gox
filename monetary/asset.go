package monetary

import (
	"fmt"
	"strings"
)

// MaxAssetPrecision is the largest precision an Asset may have.
const MaxAssetPrecision = 36

// Asset describes a unit of value for Monetary, the high-precision layer: its
// name, decimal precision, display symbol and class. It is an immutable value,
// comparable with ==. For the currencies of a product use Money and a Registry.
type Asset struct {
	name      string
	precision int
	symbol    string
	class     string
}

// The asset classes of the well-known assets.
const (
	ClassCurrency       = "currency"
	ClassCryptocurrency = "cryptocurrency"
)

// NewAsset builds an Asset. The name is required and the precision is from 0
// to MaxAssetPrecision.
func NewAsset(name string, precision int, symbol, class string) (Asset, error) {
	if name == "" {
		return Asset{}, fmt.Errorf("%w: the name is empty", ErrInvalidAsset)
	}
	if precision < 0 || precision > MaxAssetPrecision {
		return Asset{}, fmt.Errorf("%w: %s has precision %d; want 0 to %d", ErrInvalidAsset, name, precision, MaxAssetPrecision)
	}
	return Asset{name: name, precision: precision, symbol: symbol, class: class}, nil
}

func mustAsset(name string, precision int, symbol, class string) Asset {
	a, err := NewAsset(name, precision, symbol, class)
	if err != nil {
		panic(err)
	}
	return a
}

// Name returns the asset's name, such as "USD" or "BTC".
func (a Asset) Name() string { return a.name }

// Precision returns the number of decimal digits of the asset's smallest unit.
func (a Asset) Precision() int { return a.precision }

// Symbol returns the display symbol, such as "$".
func (a Asset) Symbol() string { return a.symbol }

// Class returns the asset class, such as ClassCurrency.
func (a Asset) Class() string { return a.class }

// IsZero reports whether a is the zero Asset, which is no asset.
func (a Asset) IsZero() bool { return a.name == "" }

// String returns the asset name and symbol, e.g. "USD ($)".
func (a Asset) String() string { return fmt.Sprintf("%s (%s)", a.name, a.symbol) }

// The well-known assets, each returned by a function so no caller can change
// one for the others: fiat currencies with their ISO 4217 exponent and
// cryptocurrencies with their base-unit precision.
var wellKnown = []Asset{
	mustAsset("BRL", 2, "R$", ClassCurrency),
	mustAsset("USD", 2, "$", ClassCurrency),
	mustAsset("GBP", 2, "£", ClassCurrency),
	mustAsset("CHF", 2, "CHF", ClassCurrency),
	mustAsset("JPY", 0, "¥", ClassCurrency),
	mustAsset("ARS", 2, "$", ClassCurrency),
	mustAsset("CLP", 0, "$", ClassCurrency),
	mustAsset("CAD", 2, "$", ClassCurrency),
	mustAsset("MXN", 2, "$", ClassCurrency),
	mustAsset("COP", 2, "$", ClassCurrency),
	mustAsset("BTC", 8, "BTC", ClassCryptocurrency),
	mustAsset("ETH", 18, "ETH", ClassCryptocurrency),
	mustAsset("USDT", 6, "USDT", ClassCryptocurrency),
	mustAsset("USDC", 6, "USDC", ClassCryptocurrency),
	mustAsset("DAI", 18, "DAI", ClassCryptocurrency),
	mustAsset("SOL", 9, "SOL", ClassCryptocurrency),
	mustAsset("TRX", 6, "TRX", ClassCryptocurrency),
	mustAsset("BNB", 18, "BNB", ClassCryptocurrency),
	mustAsset("MATIC", 18, "MATIC", ClassCryptocurrency),
	mustAsset("AVAX", 18, "AVAX", ClassCryptocurrency),
	mustAsset("LINK", 18, "LINK", ClassCryptocurrency),
	mustAsset("ATOM", 6, "ATOM", ClassCryptocurrency),
	mustAsset("DOGE", 8, "DOGE", ClassCryptocurrency),
	mustAsset("SHIB", 18, "SHIB", ClassCryptocurrency),
}

var (
	assetsByName   = indexAssets(func(a Asset) string { return a.name })
	assetsBySymbol = indexAssets(func(a Asset) string { return a.symbol })
)

// indexAssets maps the upper-cased key of each well-known asset to it; of two
// assets with one key (the symbol "$"), the first in the list wins.
func indexAssets(key func(Asset) string) map[string]Asset {
	m := make(map[string]Asset, len(wellKnown))
	for _, a := range wellKnown {
		k := strings.ToUpper(key(a))
		if _, taken := m[k]; !taken {
			m[k] = a
		}
	}
	return m
}

// WellKnownAssets returns the assets the package knows, fiat currencies first.
func WellKnownAssets() []Asset { return append([]Asset(nil), wellKnown...) }

// FindAssetByName looks up a well-known asset by its name, e.g. "USD",
// whatever the case.
func FindAssetByName(name string) (Asset, bool) {
	a, ok := assetsByName[strings.ToUpper(name)]
	return a, ok
}

// FindAssetBySymbol looks up a well-known asset by its display symbol,
// whatever the case. Several currencies share "$": the answer is the first of
// WellKnownAssets, USD.
func FindAssetBySymbol(symbol string) (Asset, bool) {
	a, ok := assetsBySymbol[strings.ToUpper(symbol)]
	return a, ok
}
