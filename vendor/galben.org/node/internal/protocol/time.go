package protocol

import (
	"errors"
	"math"
)

var (
	ErrInvalidInterval    = errors.New("block interval must be positive")
	ErrTimeOverflow       = errors.New("activation timestamp exceeds uint64")
	ErrBeforeParent       = errors.New("block created before parent activation")
	ErrInvalidActivation  = errors.New("invalid activation timestamp")
	ErrInvalidGenesisTime = errors.New("genesis timestamp is not aligned")
)

type TimeStatus uint8

const (
	TimeInvalid TimeStatus = iota
	PendingValidation
	PendingActivation
	TimeReady
)

// WithinClockLimit applies to incoming blocks and standalone transactions.
func WithinClockLimit(timestamp, now uint64) bool {
	return timestamp <= now || timestamp-now <= MaxFutureTimestamp
}

// BlockInterval is measured in Unix seconds.
type BlockInterval uint64

// Activation returns the next strict boundary for ordinary blocks.
func (interval BlockInterval) Activation(timestamp uint64) (uint64, error) {
	step := uint64(interval)
	if step == 0 {
		return 0, ErrInvalidInterval
	}
	delta := step - timestamp%step
	if timestamp > math.MaxUint64-delta {
		return 0, ErrTimeOverflow
	}
	return timestamp + delta, nil
}

// CheckGenesis verifies the launch time without consulting the local clock.
func (interval BlockInterval) CheckGenesis(timestamp, activation uint64) error {
	if interval == 0 {
		return ErrInvalidInterval
	}
	if timestamp%uint64(interval) != 0 {
		return ErrInvalidGenesisTime
	}
	if activation != timestamp {
		return ErrInvalidActivation
	}
	return nil
}

// CheckBlock checks ordinary blocks. PendingValidation defers processing;
// PendingActivation allows validation but prevents incorporation.
func (interval BlockInterval) CheckBlock(timestamp, activation, parentActivation, now uint64) (TimeStatus, error) {
	if timestamp < parentActivation {
		return TimeInvalid, ErrBeforeParent
	}
	expected, err := interval.Activation(timestamp)
	if err != nil {
		return TimeInvalid, err
	}
	if activation != expected {
		return TimeInvalid, ErrInvalidActivation
	}
	if !WithinClockLimit(timestamp, now) {
		return PendingValidation, nil
	}
	if now < activation {
		return PendingActivation, nil
	}
	return TimeReady, nil
}
