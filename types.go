// Package wallet provides deterministic Galben wallets and local signing.
package wallet

import (
	"errors"
	"time"

	api "galben.org/node/walletapi"
)

type (
	Network = api.Network
	Tip = api.Tip
	Account = api.Account
	Movement = api.Movement
	ID = api.ID
	Amount = api.Amount
	PublicKey = api.PublicKey
	Address = api.Address
)

// Backend must read one active network. Callbacks run synchronously.
// Backend methods must not call back into the same wallet.
type Backend interface {
	Tip() (Tip, error)
	Account(Address) (Account, error)
	Reserve(ID) (Amount, error)
	ActiveHash(uint64) ([64]byte, error)
	Movements(Address, func(Movement) error) error
	Submit([]byte) error
}

type Config struct {
	Network Network
	Backend Backend
	CreationHeight uint64
}

type Mode uint8

const (
	Locked Mode = iota
	Unlocked
	StakingOnly
	WatchOnly
)

const (
	DefaultUnlockTimeout = 5 * time.Minute
	DefaultAddressGapLimit = 100
	MaxValidity = api.MaxValidity
)

var (
	ErrInvalid = errors.New("invalid wallet input")
	ErrLocked = errors.New("wallet locked or operation not permitted")
	ErrAuth = errors.New("invalid password or damaged wallet")
	ErrNetwork = errors.New("network or genesis mismatch")
	ErrBusy = errors.New("wallet in use")
	ErrBackend = errors.New("backend unavailable or tip changed; retry")
	ErrFunds = errors.New("insufficient spendable balance")
	ErrTimestamp = errors.New("wait for a later Unix second")
	ErrPolicy = errors.New("stake authorization denied")
	ErrRejected = api.ErrRejected
	ErrConflict = errors.New("stale plan or transaction conflict")
	ErrFileSize = errors.New("wallet exceeds file size limit")
	// ErrUncertain means that the new file is in place, but a power loss
	// could still restore the previous one.
	ErrUncertain = errors.New("wallet file saved without confirmed durability")
)

type Entry struct {
	Index uint64
	Address string
	Label string
	Archived bool
}

type Metadata struct {
	ID [16]byte
	Network Network
	CreatedAt int64
	CreationHeight, NextAddressIndex uint64
	DerivationVersion int
	Watch bool
}

func ParseAmount(s string) (Amount, error) { return api.Parse(s) }
func DecodeAddress(s string) (Address, error) { return api.Decode(s) }
func EncodeAddress(a Address) (string, error) { return api.Encode(a) }
