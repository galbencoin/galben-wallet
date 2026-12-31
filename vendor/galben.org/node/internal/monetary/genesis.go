package monetary

// Genesis issuance. The total is the same in every build profile. Only the
// number of equal issuances changes.
const (
	GenesisTotalAmount   = 1_000 * UnitsPerCoin
	GenesisInitialAmount = GenesisTotalAmount / GenesisTransactionCount
)
