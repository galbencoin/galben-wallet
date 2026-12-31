package monetary

import (
	"bytes"
	"errors"
	"math/big"
)

// Errors returned when a result does not fit in an Amount.
var (
	ErrOverflow        = errors.New("amount exceeds uint128")
	ErrUnderflow       = errors.New("negative amount")
	ErrZeroDenominator = errors.New("zero denominator")
)

// FromUnits copies an exact number of minimum units into a protocol field.
func FromUnits(units *big.Int) (Amount, error) {
	var a Amount
	if units == nil {
		return a, ErrInvalidAmount
	}
	if units.Sign() < 0 {
		return a, ErrUnderflow
	}
	if units.BitLen() > AmountSize*8 {
		return a, ErrOverflow
	}
	units.FillBytes(a[:])
	return a, nil
}

// Units returns an independent integer suitable for unbounded calculations.
func (a Amount) Units() *big.Int {
	return new(big.Int).SetBytes(a[:])
}

// Cmp returns -1, 0 or 1. Big-endian order makes the byte comparison match
// the numeric comparison.
func (a Amount) Cmp(b Amount) int {
	return bytes.Compare(a[:], b[:])
}

// Add returns a+b, or ErrOverflow if the result needs more than 128 bits.
func (a Amount) Add(b Amount) (Amount, error) {
	return FromUnits(new(big.Int).Add(a.Units(), b.Units()))
}

// Sub returns a-b, or ErrUnderflow if b is greater than a.
func (a Amount) Sub(b Amount) (Amount, error) {
	if a.Cmp(b) < 0 {
		return Amount{}, ErrUnderflow
	}
	return FromUnits(new(big.Int).Sub(a.Units(), b.Units()))
}

// MulDivFloor rounds down once, after the exact multiplication.
func (a Amount) MulDivFloor(numerator, denominator uint64) (Amount, error) {
	if denominator == 0 {
		return Amount{}, ErrZeroDenominator
	}
	// Units returned a private copy, so it can be reused for the product.
	product := a.Units()
	product.Mul(product, new(big.Int).SetUint64(numerator))
	return FromUnits(product.Quo(product, new(big.Int).SetUint64(denominator)))
}

// Sum keeps the full result even when it exceeds a single amount field.
func Sum(amounts ...Amount) *big.Int {
	total := new(big.Int)
	var units big.Int
	for i := range amounts {
		total.Add(total, units.SetBytes(amounts[i][:]))
	}
	return total
}
