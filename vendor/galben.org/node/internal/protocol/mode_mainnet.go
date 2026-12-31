//go:build !testnet

package protocol

// Consensus values selected by the default build profile.
const (
	CompiledNetworkMode = ProductionNetwork

	// Maximum clock lead in seconds for incoming blocks and transactions.
	MaxFutureTimestamp = 60
)
