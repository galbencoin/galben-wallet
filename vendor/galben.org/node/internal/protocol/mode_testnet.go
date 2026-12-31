//go:build testnet

package protocol

// Consensus values selected by the testnet build tag.
const (
	CompiledNetworkMode = TestNetwork

	// Maximum clock lead in seconds for incoming blocks and transactions.
	MaxFutureTimestamp = 120
)
