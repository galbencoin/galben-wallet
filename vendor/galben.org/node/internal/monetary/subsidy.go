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
	n, d := big.NewInt(InitialBlockSubsidy), big.NewInt(1)
	floor := big.NewInt(MinimumBlockSubsidy)
	for i := uint64(0); i < height/SubsidyReductionInterval; i++ {
		n.Mul(n, big.NewInt(ReductionDenominator-ReductionNumerator))
		d.Mul(d, big.NewInt(ReductionDenominator))
		if n.Cmp(new(big.Int).Mul(floor, d)) <= 0 {
			return FromUnits(floor)
		}
	}
	return FromUnits(n.Quo(n, d))
}

// MedianFees expects exactly the preceding window of ordinary blocks once full.
func MedianFees(height uint64, history []Amount) (Amount, error) {
	if height <= SubsidyFeeWindow {
		return Amount{}, nil
	}
	if len(history) != SubsidyFeeWindow {
		return Amount{}, errors.New("incomplete or oversized fee window")
	}
	fees := slices.Clone(history)
	slices.SortFunc(fees, Amount.Cmp)
	mid := len(fees) / 2
	sum := Sum(fees[mid-1], fees[mid])
	return FromUnits(sum.Rsh(sum, 1))
}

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
	minimum := big.NewInt(MinimumBlockSubsidy)
	if subsidy.Units().Cmp(minimum) < 0 {
		return FromUnits(minimum)
	}
	return subsidy, nil
}
