//go:build !testnet

package protocol

const (
	CompiledNetworkMode = ProductionNetwork

	// Maximum clock lead in seconds for incoming blocks and transactions.
	MaxFutureTimestamp = 60
)
