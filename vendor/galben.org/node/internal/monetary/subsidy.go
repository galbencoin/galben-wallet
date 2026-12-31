package monetary

import (
	"errors"
	"math/big"
	"slices"
)

// BaseSubsidy keeps an exact ratio between reductions. The permanent floor
// bounds the loop even for the largest possible height.
func BaseSubsidy(height uint64) (Amount, error) {
	if height == 0 {
		return Amount{}, nil
	}
	// Keep the subsidy as n/d and round only once at the end.
	n, d := big.NewInt(InitialBlockSubsidy), big.NewInt(1)
	floor := big.NewInt(MinimumBlockSubsidy)
	for i := uint64(0); i < height/SubsidyReductionInterval; i++ {
		n.Mul(n, big.NewInt(ReductionDenominator-ReductionNumerator))
		d.Mul(d, big.NewInt(ReductionDenominator))
		// Compare n/d with the floor without dividing. Later reductions can
		// only lower the value, so the loop can stop here.
		if n.Cmp(new(big.Int).Mul(floor, d)) <= 0 {
			return FromUnits(floor)
		}
	}
	return FromUnits(n.Quo(n, d))
}

// MedianFees expects exactly the preceding window of ordinary blocks once full.
func MedianFees(height uint64, history []Amount) (Amount, error) {
	// The first blocks do not have a complete window yet.
	if height <= SubsidyFeeWindow {
		return Amount{}, nil
	}
	if len(history) != SubsidyFeeWindow {
		return Amount{}, errors.New("incomplete or oversized fee window")
	}
	// Sort a copy to leave the caller's history untouched.
	fees := slices.Clone(history)
	slices.SortFunc(fees, Amount.Cmp)
	// The window length is even, so average the two middle values.
	mid := len(fees) / 2
	sum := Sum(fees[mid-1], fees[mid])
	return FromUnits(sum.Rsh(sum, 1))
}

// BlockSubsidy returns the subsidy paid at height. It takes the base subsidy
// and deducts half the median fees, limited to half the base. The result
// never falls below MinimumBlockSubsidy.
func BlockSubsidy(height uint64, history []Amount) (Amount, error) {
	if height == 0 {
		return Amount{}, nil
	}
	base, err := BaseSubsidy(height)
	if err != nil {
		return Amount{}, err
	}
	median, err := MedianFees(height, history)
	if err != nil {
		return Amount{}, err
	}
	// Deduct a fraction of the median, up to a fraction of the base. Each one
	// is rounded down on its own.
	discount, err := median.MulDivFloor(FeeAdjustmentRateNumerator, FeeAdjustmentRateDenominator)
	if err != nil {
		return Amount{}, err
	}
	limit, err := base.MulDivFloor(FeeAdjustmentCapNumerator, FeeAdjustmentCapDenominator)
	if err != nil {
		return Amount{}, err
	}
	if discount.Cmp(limit) > 0 {
		discount = limit
	}
	subsidy, err := base.Sub(discount)
	if err != nil {
		return Amount{}, err
	}
	// The permanent minimum applies after the deduction.
	minimum := big.NewInt(MinimumBlockSubsidy)
	if subsidy.Units().Cmp(minimum) < 0 {
		return FromUnits(minimum)
	}
	return subsidy, nil
}
