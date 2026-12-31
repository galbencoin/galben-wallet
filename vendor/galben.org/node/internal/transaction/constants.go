package transaction

import (
	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
)

// Wire format and limits. All exported values are consensus rules.
const (
	// Transaction format version.
	Version = 0x01

	// Operation codes.
	TypeTransfer          = 0x01
	TypeFeePayment        = 0x02
	TypeBlockSubsidy      = 0x03
	TypeStakeDeposit      = 0x04
	TypeGenesisIssuance   = 0x05
	TypeGenesisWithdrawal = 0x06
	TypeBatchTransfer     = 0x08

	// Fee limits in minimum units for transfers and stake deposits.
	MinimumFee = 1
	MaximumFee = 10_000

	// Smallest amount in minimum units (0.0001 GLB) that a transfer or genesis
	// withdrawal can pay to a recipient. Every node keeps each funded account
	// in memory, so opening one must have a cost.
	MinimumPayment = 10_000

	// Recipient limits for batch transfers.
	MinBatchRecipients          = 2
	MaxRecipientsPerTransaction = 100

	// Maximum number of eligible heights, including the final height.
	MaxTransactionValidityBlocks = 2_016

	// Field sizes in bytes. The prefix contains the version and type.
	PrefixSize           = 2
	HashSize             = 48
	TimestampSize        = 8
	ValidUntilHeightSize = 8
	GenesisSaltSize      = 16
	RecipientCountSize   = 2
	RecipientSize        = identity.AddressSize + monetary.AmountSize

	// Signed transfers excluding the sender and recipients.
	transferBaseSize = PrefixSize + TimestampSize + ValidUntilHeightSize + monetary.AmountSize + identity.SignatureSize

	// Single transfers and fixed portions of batch transfers in bytes.
	TransferSize          = transferBaseSize + identity.PublicKeySize + RecipientSize
	BatchTransferBaseSize = transferBaseSize + identity.PublicKeySize + RecipientCountSize

	// Serialized sizes in bytes for the remaining operations.
	RewardPaymentSize     = PrefixSize + RecipientSize
	StakeDepositSize      = PrefixSize + identity.PublicKeySize + 2*monetary.AmountSize + identity.SignatureSize
	GenesisIssuanceSize   = PrefixSize + GenesisSaltSize + monetary.AmountSize
	GenesisWithdrawalSize = PrefixSize + TimestampSize + ValidUntilHeightSize + HashSize + RecipientSize
)
