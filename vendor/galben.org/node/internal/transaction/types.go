package transaction

import (
	"bytes"
	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
)

// Recipient is one ordered payment in a batch transfer.
type Recipient struct {
	RecipientAddress [identity.AddressSize]byte
	Amount           monetary.Amount
}

// Transfer (0x01) identifies the sender by public key.
type Transfer struct {
	Version          uint8
	Type             uint8
	Timestamp        uint64
	ValidUntilHeight uint64
	SenderPublicKey  [identity.PublicKeySize]byte
	RecipientAddress [identity.AddressSize]byte
	Amount           monetary.Amount
	Fee              monetary.Amount
	Signature        [identity.SignatureSize]byte
}

// FeePayment (0x02) pays the total fees collected in the block.
type FeePayment struct {
	Version          uint8
	Type             uint8
	RecipientAddress [identity.AddressSize]byte
	Amount           monetary.Amount
}

// BlockSubsidy (0x03) pays the effective subsidy for the block.
type BlockSubsidy struct {
	Version          uint8
	Type             uint8
	RecipientAddress [identity.AddressSize]byte
	Amount           monetary.Amount
}

// StakeDeposit (0x04) temporarily locks the sender's stake.
type StakeDeposit struct {
	Version         uint8
	Type            uint8
	SenderPublicKey [identity.PublicKeySize]byte
	Amount          monetary.Amount
	Fee             monetary.Amount
	Signature       [identity.SignatureSize]byte
}

// GenesisIssuance (0x05) creates a distinct allocation in the genesis block.
type GenesisIssuance struct {
	Version     uint8
	Type        uint8
	GenesisSalt [GenesisSaltSize]byte
	Amount      monetary.Amount
}

// GenesisWithdrawal (0x06) spends part or all of a genesis allocation.
type GenesisWithdrawal struct {
	Version                uint8
	Type                   uint8
	Timestamp              uint64
	ValidUntilHeight       uint64
	GenesisTransactionHash [HashSize]byte
	RecipientAddress       [identity.AddressSize]byte
	Amount                 monetary.Amount
}

// BatchTransfer (0x08) identifies the sender by public key.
// RecipientCount must match len(Recipients) and be in the range [2, 100].
type BatchTransfer struct {
	Version          uint8
	Type             uint8
	Timestamp        uint64
	ValidUntilHeight uint64
	SenderPublicKey  [identity.PublicKeySize]byte
	RecipientCount   uint16
	Recipients       []Recipient
	Fee              monetary.Amount
	Signature        [identity.SignatureSize]byte
}

// SamePayment compares canonical, validated transfer encodings. In version
// one, only the trailing fee and signature may change during replacement.
func SamePayment(a, b []byte) bool {
	if len(a) != len(b) || len(a) < 2 || a[0] != Version || (a[1] != TypeTransfer && a[1] != TypeBatchTransfer) {
		return false
	}
	end := len(a) - identity.SignatureSize - len(monetary.Amount{})
	return end > 2 && bytes.Equal(a[:end], b[:end])
}
