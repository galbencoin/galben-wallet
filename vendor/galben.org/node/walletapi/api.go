// Package walletapi exposes the node primitives used by external wallet modules.
package walletapi

import (
	"io/fs"
	"math/big"

	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
	"galben.org/node/internal/storage/files"
	"galben.org/node/internal/transaction"
)

// Aliases of the internal types. They let external modules use the types
// without importing internal packages.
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

// Protocol limits that wallets need.
const (
	SeedSize = identity.SeedSize
	MaxRecipients = transaction.MaxRecipientsPerTransaction
	MaxValidity = transaction.MaxTransactionValidityBlocks
	// MinimumPayment is the smallest amount per recipient, in minimum units.
	MinimumPayment = transaction.MinimumPayment
)

// Key derives the signing key from a seed and clears its copy of the seed.
func Key(seed [SeedSize]byte) *PrivateKey {
	defer clear(seed[:])
	return identity.NewKeyFromSeed(seed)
}

// The following functions expose the operations of the internal packages
// without changes.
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

// Payment creates an unsigned transfer, or a batch transfer if there are
// several recipients.
func Payment(ts, until uint64, pk PublicKey, rs []Recipient, fee Amount) (Transaction, error) {
	if len(rs) == 1 {
		return transaction.NewTransfer(ts, until, pk, rs[0], fee)
	}
	return transaction.NewBatchTransfer(ts, until, pk, rs, fee)
}

// Withdrawal creates a payment from a genesis issuance.
func Withdrawal(ts, until uint64, source ID, recipient Recipient) (*GenesisWithdrawal, error) {
	return transaction.NewGenesisWithdrawal(ts, until, source, recipient)
}

// Deposit creates an unsigned stake deposit.
func Deposit(pk PublicKey, amount, fee Amount) (*StakeDeposit, error) {
	return transaction.NewStakeDeposit(pk, amount, fee)
}

// Errors of StatPrivateFile and ReadPrivateFile.
var (
	ErrPrivateFile = files.ErrPrivate
	ErrPrivateFileSize = files.ErrSize
)

// PublishFile writes a complete private file and makes it visible in one step.
// Without replace, an existing file is kept and the error matches
// fs.ErrExist. The result reports whether path already holds the new data. If
// it comes with an error, a power failure could still undo the publication.
func PublishFile(path, prefix string, data []byte, replace bool) (published bool, err error) {
	return files.Publish(path, prefix, data, replace)
}

// StatPrivateFile describes a regular file that only its owner can access,
// without opening it or following links.
func StatPrivateFile(path string) (fs.FileInfo, error) { return files.StatPrivate(path) }

// ReadPrivateFile reads a complete private file of minimum to maximum bytes. It
// also returns the identity of the file that it read. The caller must clear the
// data.
func ReadPrivateFile(path string, minimum, maximum int) ([]byte, fs.FileInfo, error) {
	return files.ReadPrivate(path, minimum, maximum)
}
