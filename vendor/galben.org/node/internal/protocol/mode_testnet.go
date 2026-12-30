//go:build testnet

package protocol

const (
	CompiledNetworkMode = TestNetwork

	// Maximum clock lead in seconds for incoming blocks and transactions.
	MaxFutureTimestamp = 120
)
