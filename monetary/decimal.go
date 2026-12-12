package monetary

import (
	"math"
	"math/big"
	"strconv"
	"strings"
)

// splitDecimal checks that s is a canonical decimal and returns its sign and
// its integer and fraction digits. Canonical: an optional minus, an integer
// part with no leading zeros ("0" itself is fine), and optionally a point
// followed by at least one digit. Zero has no sign: "-0" and "-0.00" are not
// canonical.
func splitDecimal(s string) (neg bool, whole, frac string, err error) {
	rest := s
	if strings.HasPrefix(rest, "-") {
		neg, rest = true, rest[1:]
	}
	whole, frac, hasPoint := strings.Cut(rest, ".")
	if whole == "" || !allDigits(whole) || (len(whole) > 1 && whole[0] == '0') {
		return false, "", "", ErrInvalidDecimal
	}
	if hasPoint && (frac == "" || !allDigits(frac)) {
		return false, "", "", ErrInvalidDecimal
	}
	if neg && strings.Trim(whole+frac, "0") == "" {
		return false, "", "", ErrInvalidDecimal
	}
	return neg, whole, frac, nil
}

func allDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseDecimal returns the integer of minor units a canonical decimal names at
// a scale. More fraction digits than the scale is ErrPrecision; a value that
// does not fit an int64 is ErrOverflow.
func parseDecimal(s string, scale int) (int64, error) {
	neg, whole, frac, err := splitDecimal(s)
	if err != nil {
		return 0, err
	}
	if len(frac) > scale {
		return 0, ErrPrecision
	}
	digits := whole + frac + strings.Repeat("0", scale-len(frac))
	if neg {
		digits = "-" + digits
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, ErrOverflow
	}
	return n, nil
}

// formatDecimal renders an integer of minor units as a canonical decimal with
// exactly scale fraction digits.
func formatDecimal(minor int64, scale int) string {
	neg := minor < 0
	var digits string
	if minor == math.MinInt64 {
		digits = new(big.Int).Abs(big.NewInt(minor)).String()
	} else {
		if neg {
			minor = -minor
		}
		digits = strconv.FormatInt(minor, 10)
	}
	return formatDigits(neg, digits, scale)
}

func formatDigits(neg bool, digits string, scale int) string {
	if scale > 0 {
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale-len(digits)+1) + digits
		}
		digits = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
	}
	if neg {
		return "-" + digits
	}
	return digits
}
