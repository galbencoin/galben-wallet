package transaction

import (
	"crypto/rand"
	"math/big"
	"slices"

	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
)

func checked[T Transaction](tx T) (T, error) {
	if err := ValidateBasic(tx); err != nil {
		var zero T
		return zero, err
	}
	return tx, nil
}

func NewTransfer(ts, until uint64, key identity.PublicKey, r Recipient, fee monetary.Amount) (*Transfer, error) {
	return checked(&Transfer{Version: Version, Type: TypeTransfer, Timestamp: ts, ValidUntilHeight: until, SenderPublicKey: key, RecipientAddress: r.RecipientAddress, Amount: r.Amount, Fee: fee})
}
func NewBatchTransfer(ts, until uint64, key identity.PublicKey, rs []Recipient, fee monetary.Amount) (*BatchTransfer, error) {
	if _, err := batchSize(BatchTransferBaseSize, len(rs)); err != nil {
		return nil, err
	}
	return checked(&BatchTransfer{Version: Version, Type: TypeBatchTransfer, Timestamp: ts, ValidUntilHeight: until, SenderPublicKey: key, Recipients: slices.Clone(rs), RecipientCount: uint16(len(rs)), Fee: fee})
}
func NewStakeDeposit(key identity.PublicKey, amount, fee monetary.Amount) (*StakeDeposit, error) {
	return checked(&StakeDeposit{Version: Version, Type: TypeStakeDeposit, SenderPublicKey: key, Amount: amount, Fee: fee})
}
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
func NewGenesisWithdrawal(ts, until uint64, source [HashSize]byte, r Recipient) (*GenesisWithdrawal, error) {
	return checked(&GenesisWithdrawal{Version: Version, Type: TypeGenesisWithdrawal, Timestamp: ts, ValidUntilHeight: until, GenesisTransactionHash: source, RecipientAddress: r.RecipientAddress, Amount: r.Amount})
}
func NewFeePayment(r Recipient) (*FeePayment, error) {
	return checked(&FeePayment{Version: Version, Type: TypeFeePayment, RecipientAddress: r.RecipientAddress, Amount: r.Amount})
}
func NewBlockSubsidy(r Recipient) (*BlockSubsidy, error) {
	return checked(&BlockSubsidy{Version: Version, Type: TypeBlockSubsidy, RecipientAddress: r.RecipientAddress, Amount: r.Amount})
}
