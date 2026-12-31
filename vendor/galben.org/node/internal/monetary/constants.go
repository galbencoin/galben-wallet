package monetary

// Monetary policy parameters. They are consensus rules, so changing any of
// them creates an incompatible network.
const (
	// GLB precision and unsigned amount size in bytes.
	DecimalPlaces = 8
	UnitsPerCoin  = 100_000_000
	AmountSize    = 16

	// Base subsidies in minimum units and reduction interval in blocks.
	InitialBlockSubsidy      = 10 * UnitsPerCoin
	MinimumBlockSubsidy      = UnitsPerCoin
	SubsidyReductionInterval = 105_120

	// Fraction deducted at each reduction.
	ReductionNumerator   = 1
	ReductionDenominator = 10

	// Previous ordinary blocks used to calculate median fees.
	SubsidyFeeWindow = 2_016

	// Fraction of median fees deducted from the base subsidy.
	FeeAdjustmentRateNumerator   = 1
	FeeAdjustmentRateDenominator = 2

	// Maximum deduction as a fraction of the base subsidy.
	FeeAdjustmentCapNumerator   = 1
	FeeAdjustmentCapDenominator = 2

	// Blocks before subsidy and fee payments can be spent.
	RewardMaturityBlocks = 1
)
