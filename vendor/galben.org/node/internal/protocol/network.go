package protocol

import (
	"errors"

	"galben.org/node/internal/poas/pow"
)

// testnetBaseDifficulty keeps test blocks cheap to mine on a CPU.
const testnetBaseDifficulty = 10

// NetworkMode identifies the build profile that a network belongs to.
type NetworkMode uint8

// Network modes. Zero is reserved so that an unset mode is always invalid.
const (
	TestNetwork NetworkMode = iota + 1
	ProductionNetwork
)

// Consensus holds the difficulty parameters calibrated per network.
type Consensus = pow.Parameters

// BlockRules are runtime testnet settings. The zero struct selects the
// compiled rules. These fields are not part of the network identifier.
type BlockRules struct {
	MinimumBlockInterval        uint64
	ASRWindow                   uint64
	StakeActivationHeight       uint64
	StakeLockBlocks             uint64
	MaxBlockSize                int
	MaxTransactionsPerBlock     int
	MaxRecipientsPerTransaction int
}

// NetworkConfig describes an existing network, after genesis creation.
type NetworkConfig struct {
	Mode             NetworkMode
	ChainID          [ChainIDSize]byte
	GenesisBlockHash [pow.HashSize]byte
	Consensus        Consensus
	Rules            BlockRules
}

// NewTestNetwork uses the functional testing parameters only.
func NewTestNetwork(id [ChainIDSize]byte, genesis [pow.HashSize]byte) (NetworkConfig, error) {
	return newNetwork(TestNetwork, id, genesis, Consensus{
		BaseDifficulty:           testnetBaseDifficulty,
		DifficultyGrowthInterval: pow.DifficultyGrowthInterval,
	})
}

// NewProductionNetwork requires explicit calibration and has no test fallback.
func NewProductionNetwork(id [ChainIDSize]byte, genesis [pow.HashSize]byte, params Consensus) (NetworkConfig, error) {
	return newNetwork(ProductionNetwork, id, genesis, params)
}

// newNetwork builds the configuration and returns it only if it is valid.
func newNetwork(mode NetworkMode, id [ChainIDSize]byte, genesis [pow.HashSize]byte, params Consensus) (NetworkConfig, error) {
	cfg := NetworkConfig{Mode: mode, ChainID: id, GenesisBlockHash: genesis, Consensus: params}
	if err := cfg.Validate(); err != nil {
		return NetworkConfig{}, err
	}
	return cfg, nil
}

// Validate checks the compiled profile, nonzero identifiers, difficulty and
// permission to override rules. The block package checks individual rule values.
func (cfg NetworkConfig) Validate() error {
	if cfg.Mode != TestNetwork && cfg.Mode != ProductionNetwork {
		return errors.New("unknown network mode")
	}
	// Interval and clock limits are compiled in, so a binary can only serve
	// the network mode that it was built for.
	if cfg.Mode != CompiledNetworkMode {
		return errors.New("network mode does not match compiled consensus profile")
	}
	if cfg.ChainID == [ChainIDSize]byte{} {
		return errors.New("missing chain ID")
	}
	if cfg.GenesisBlockHash == [pow.HashSize]byte{} {
		return errors.New("missing genesis block hash")
	}
	if cfg.Rules != (BlockRules{}) && cfg.Mode != TestNetwork {
		return errors.New("experimental block rules require testnet")
	}
	if cfg.Consensus.BaseDifficulty <= 1 || cfg.Consensus.DifficultyGrowthInterval == 0 {
		return errors.New("invalid difficulty parameters")
	}
	return nil
}
