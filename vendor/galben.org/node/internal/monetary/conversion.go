package monetary

import (
	"errors"
	"math/big"
	"strings"
)

// ErrInvalidAmount reports malformed text, a nil integer or excess precision.
var ErrInvalidAmount = errors.New("invalid or inexact GLB amount")

// ParseGLB accepts unsigned decimal GLB without whitespace or exponents.
// Digits beyond the protocol precision must all be zero.
func ParseGLB(text string) (Amount, error) {
	whole, fraction, point := strings.Cut(text, ".")
	if whole == "" || (point && fraction == "") {
		return Amount{}, ErrInvalidAmount
	}
	// Accept ASCII digits only. This excludes signs, spaces and exponents.
	for _, part := range []string{whole, fraction} {
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return Amount{}, ErrInvalidAmount
			}
		}
	}
	// Trim insignificant zeros so that they do not count toward the limits.
	whole = strings.TrimLeft(whole, "0")
	fraction = strings.TrimRight(fraction, "0")
	if len(fraction) > DecimalPlaces {
		return Amount{}, ErrInvalidAmount
	}
	// Bound the decimal input before allocating a big integer.
	if len(whole) > 39-DecimalPlaces {
		return Amount{}, ErrOverflow
	}
	// Join both parts as a whole number of minimum units.
	digits := whole + fraction + strings.Repeat("0", DecimalPlaces-len(fraction))
	units, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return Amount{}, ErrInvalidAmount
	}
	return FromUnits(units)
}

// String formats GLB with exactly eight fractional digits.
func (a Amount) String() string {
	// Units has no sign. Pad small values to keep a digit before the point.
	digits := a.Units().String()
	if len(digits) <= DecimalPlaces {
		digits = strings.Repeat("0", DecimalPlaces+1-len(digits)) + digits
	}
	i := len(digits) - DecimalPlaces
	return digits[:i] + "." + digits[i:]
}
