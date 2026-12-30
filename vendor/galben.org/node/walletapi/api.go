// Package walletapi exposes the node primitives used by external wallet modules.
package walletapi

import (
	"math/big"

	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
	"galben.org/node/internal/transaction"
)

type (
	Amount = monetary.Amount
	PublicKey = identity.PublicKey
	Address = identity.Address
	PrivateKey = identity.PrivateKey
	Recipient = transaction.Recipient
	Context = transaction.Context
	Transaction = transaction.Transaction
	Transfer = transaction.Transfer
	BatchTransfer = transaction.BatchTransfer
	StakeDeposit = transaction.StakeDeposit
	GenesisWithdrawal = transaction.GenesisWithdrawal
	FeePayment = transaction.FeePayment
	BlockSubsidy = transaction.BlockSubsidy
	ID = [transaction.HashSize]byte
)

const (
	SeedSize = identity.SeedSize
	MaxRecipients = transaction.MaxRecipientsPerTransaction
	MaxValidity = transaction.MaxTransactionValidityBlocks
	// MinimumPayment is the smallest amount per recipient, in minimum units.
	MinimumPayment = transaction.MinimumPayment
)

func Key(seed [SeedSize]byte) *PrivateKey {
	defer clear(seed[:])
	return identity.NewKeyFromSeed(seed)
}

func AddressOf(pk PublicKey) Address { return identity.DeriveAddress(pk) }
func Encode(a Address) (string, error) { return identity.EncodeAddress(a) }
func Decode(s string) (Address, error) { return identity.DecodeAddress(s) }
func Parse(s string) (Amount, error) { return monetary.ParseGLB(s) }
func FromUnits(n *big.Int) (Amount, error) { return monetary.FromUnits(n) }
func ValidFee(fee Amount) bool { return transaction.ValidFee(fee) }
func ValidPayment(amount Amount) bool { return transaction.ValidPayment(amount) }
func CheckHeight(next, until uint64) error { return transaction.CheckValidity(next, until) }
func Marshal(tx Transaction) ([]byte, error) { return transaction.Marshal(tx) }
func Unmarshal(raw []byte) (Transaction, error) { return transaction.Unmarshal(raw) }

func Payment(ts, until uint64, pk PublicKey, rs []Recipient, fee Amount) (Transaction, error) {
	if len(rs) == 1 {
		return transaction.NewTransfer(ts, until, pk, rs[0], fee)
	}
	return transaction.NewBatchTransfer(ts, until, pk, rs, fee)
}

func Withdrawal(ts, until uint64, source ID, recipient Recipient) (*GenesisWithdrawal, error) {
	return transaction.NewGenesisWithdrawal(ts, until, source, recipient)
}

func Deposit(pk PublicKey, amount, fee Amount) (*StakeDeposit, error) {
	return transaction.NewStakeDeposit(pk, amount, fee)
}
