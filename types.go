// Package wallet provides deterministic Galben wallets and local signing.
package wallet

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	api "galben.org/node/walletapi"
)

// Types of the node API that appear in the public methods of the wallet.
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

// Config identifies the network of the wallet and the backend it queries. A
// nil backend allows offline operations only. The optional logger never
// receives addresses, amounts, identifiers or keys.
//
// Synchronized reports whether the node has the current chain. A discovery is
// only final if it was true from beginning to end. A nil function means that it
// always is.
type Config struct {
	Network Network
	Backend Backend
	CreationHeight uint64
	Synchronized func() bool
	Logger *slog.Logger
}

// Mode is the current capability of an open wallet.
type Mode uint8

// Modes from least to most capable, except WatchOnly, which never has a seed.
const (
	Locked Mode = iota
	Unlocked
	StakingOnly
	WatchOnly
)

// Defaults and limits of the public API.
const (
	DefaultUnlockTimeout = 5 * time.Minute
	DefaultAddressGapLimit = 100
	MaxValidity = api.MaxValidity
)

// Errors that the host can classify with errors.Is.
var (
	ErrInvalid = errors.New("invalid wallet input")
	// The following ones name the wrong input. They also match ErrInvalid.
	ErrAddress = fmt.Errorf("%w: address", ErrInvalid)
	ErrAmount = fmt.Errorf("%w: amount", ErrInvalid)
	ErrFee = fmt.Errorf("%w: fee", ErrInvalid)
	ErrMnemonic = fmt.Errorf("%w: recovery phrase", ErrInvalid)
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

// Entry is one stored address. The index selects its derived key.
type Entry struct {
	Index uint64
	Address string
	Label string
	Archived bool
}

// Metadata contains the public data of a wallet file.
//
// DiscoveryPending means that a restored wallet has not completed a search of
// its addresses. HistoryIncomplete means that the node had already pruned some
// of the blocks that the wallet still had to read.
type Metadata struct {
	ID [16]byte
	Network Network
	CreatedAt int64
	CreationHeight, NextAddressIndex uint64
	DerivationVersion int
	Watch bool
	DiscoveryPending, HistoryIncomplete bool
}

// ParseAmount, DecodeAddress and EncodeAddress let the host handle amounts
// and addresses without importing the node module.
func ParseAmount(s string) (Amount, error) {
	n, err := api.Parse(s)
	if err != nil {
		return Amount{}, errors.Join(ErrAmount, err)
	}
	return n, nil
}
func DecodeAddress(s string) (Address, error) {
	a, err := api.Decode(s)
	if err != nil {
		return Address{}, errors.Join(ErrAddress, err)
	}
	return a, nil
}
func EncodeAddress(a Address) (string, error) { return api.Encode(a) }
