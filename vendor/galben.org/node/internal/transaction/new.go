package transaction

import (
	"crypto/rand"
	"math/big"
	"slices"

	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
)

// checked returns tx only if it passes the basic checks.
func checked[T Transaction](tx T) (T, error) {
	if err := ValidateBasic(tx); err != nil {
		var zero T
		return zero, err
	}
	return tx, nil
}

// NewTransfer creates an unsigned transfer. Call Context.Sign before sending
// it.
func NewTransfer(ts, until uint64, key identity.PublicKey, r Recipient, fee monetary.Amount) (*Transfer, error) {
	return checked(&Transfer{Version: Version, Type: TypeTransfer, Timestamp: ts, ValidUntilHeight: until, SenderPublicKey: key, RecipientAddress: r.RecipientAddress, Amount: r.Amount, Fee: fee})
}

// NewBatchTransfer creates an unsigned transfer with several recipients. It
// copies rs, so the caller can reuse the slice.
func NewBatchTransfer(ts, until uint64, key identity.PublicKey, rs []Recipient, fee monetary.Amount) (*BatchTransfer, error) {
	if _, err := batchSize(BatchTransferBaseSize, len(rs)); err != nil {
		return nil, err
	}
	return checked(&BatchTransfer{Version: Version, Type: TypeBatchTransfer, Timestamp: ts, ValidUntilHeight: until, SenderPublicKey: key, Recipients: slices.Clone(rs), RecipientCount: uint16(len(rs)), Fee: fee})
}

// NewStakeDeposit creates an unsigned deposit for the block being built.
func NewStakeDeposit(key identity.PublicKey, amount, fee monetary.Amount) (*StakeDeposit, error) {
	return checked(&StakeDeposit{Version: Version, Type: TypeStakeDeposit, SenderPublicKey: key, Amount: amount, Fee: fee})
}

// NewGenesisIssuance creates one allocation with a random salt. The salt
// gives equal allocations different identifiers.
func NewGenesisIssuance() (*GenesisIssuance, error) {
	amount, err := monetary.FromUnits(big.NewInt(monetary.GenesisInitialAmount))
	if err != nil {
		return nil, err
	}
	tx := &GenesisIssuance{Version: Version, Type: TypeGenesisIssuance, Amount: amount}
	if _, err := rand.Read(tx.GenesisSalt[:]); err != nil {
		return nil, err
	}
	return tx, nil
}

// NewGenesisWithdrawal creates a payment from the issuance identified by
// source. It carries no signature. The state checks only the remaining
// reserve and the withdrawal history of the recipient.
func NewGenesisWithdrawal(ts, until uint64, source [HashSize]byte, r Recipient) (*GenesisWithdrawal, error) {
	return checked(&GenesisWithdrawal{Version: Version, Type: TypeGenesisWithdrawal, Timestamp: ts, ValidUntilHeight: until, GenesisTransactionHash: source, RecipientAddress: r.RecipientAddress, Amount: r.Amount})
}

// NewFeePayment creates the payment of the total block fees.
func NewFeePayment(r Recipient) (*FeePayment, error) {
	return checked(&FeePayment{Version: Version, Type: TypeFeePayment, RecipientAddress: r.RecipientAddress, Amount: r.Amount})
}

// NewBlockSubsidy creates the payment of the block subsidy.
func NewBlockSubsidy(r Recipient) (*BlockSubsidy, error) {
	return checked(&BlockSubsidy{Version: Version, Type: TypeBlockSubsidy, RecipientAddress: r.RecipientAddress, Amount: r.Amount})
}
