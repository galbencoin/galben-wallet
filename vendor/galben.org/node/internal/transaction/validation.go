package transaction

import (
	"errors"
	"fmt"
	"math/big"

	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
	"galben.org/node/internal/protocol"
)

// Errors that callers match with errors.Is to classify a rejected
// transaction.
var (
	ErrFee       = errors.New("fee outside allowed range")
	ErrPayment   = errors.New("invalid payment")
	ErrValidity  = errors.New("transaction outside its inclusion window")
	ErrTimestamp = errors.New("transaction timestamp exceeds limit")

	// ErrNotYetEligible also matches ErrValidity. The transaction has not
	// expired and becomes eligible at a later height.
	ErrNotYetEligible = fmt.Errorf("%w: expiry height too far ahead", ErrValidity)
)

// FromUnits only fails for values outside the unsigned 128-bit range.
var minimumPayment, _ = monetary.FromUnits(big.NewInt(MinimumPayment))

// ValidPayment checks the amount sent to one recipient of a transfer or
// genesis withdrawal. Rewards and stake deposits have no such minimum.
func ValidPayment(amount monetary.Amount) bool { return amount.Cmp(minimumPayment) >= 0 }

// ValidFee checks the fee range that applies to transfers and stake deposits.
func ValidFee(fee monetary.Amount) bool {
	n := fee.Units()
	return n.IsUint64() && n.Uint64() >= MinimumFee && n.Uint64() <= MaximumFee
}

// TotalFees validates every transaction and adds up the fees. Types without a
// fee do not contribute to the total.
func TotalFees(txs []Transaction) (monetary.Amount, error) {
	total := new(big.Int)
	for _, tx := range txs {
		if err := ValidateBasic(tx); err != nil {
			return monetary.Amount{}, err
		}
		var fee monetary.Amount
		switch t := tx.(type) {
		case *Transfer:
			fee = t.Fee
		case *StakeDeposit:
			fee = t.Fee
		case *BatchTransfer:
			fee = t.Fee
		default:
			continue
		}
		total.Add(total, fee.Units())
	}
	return monetary.FromUnits(total)
}

// checkPayments applies the common rules for transfers. Recipients must be
// distinct, different from the sender and receive at least the minimum
// payment.
func checkPayments(sender identity.Address, rs []Recipient, fee monetary.Amount) error {
	if !ValidFee(fee) {
		return ErrFee
	}
	if sender == (identity.Address{}) {
		return identity.ErrAddress
	}
	seen := make(map[identity.Address]bool, len(rs))
	for _, r := range rs {
		a := r.RecipientAddress
		if a == (identity.Address{}) || a == sender || seen[a] || !ValidPayment(r.Amount) {
			return ErrPayment
		}
		seen[a] = true
	}
	return nil
}

// ValidateBasic is independent of balances and signature checks.
func ValidateBasic(tx Transaction) error {
	switch t := tx.(type) {
	case *Transfer:
		if t == nil || t.Version != Version || t.Type != TypeTransfer {
			return ErrFormat
		}
		return checkPayments(identity.DeriveAddress(t.SenderPublicKey), []Recipient{{t.RecipientAddress, t.Amount}}, t.Fee)
	case *BatchTransfer:
		if t == nil || t.Version != Version || t.Type != TypeBatchTransfer || int(t.RecipientCount) != len(t.Recipients) {
			return ErrFormat
		}
		if _, err := batchSize(BatchTransferBaseSize, len(t.Recipients)); err != nil {
			return err
		}
		return checkPayments(identity.DeriveAddress(t.SenderPublicKey), t.Recipients, t.Fee)
	case *FeePayment:
		if t == nil || t.Version != Version || t.Type != TypeFeePayment {
			return ErrFormat
		}
		if t.RecipientAddress == (identity.Address{}) {
			return identity.ErrAddress
		}
	case *BlockSubsidy:
		if t == nil || t.Version != Version || t.Type != TypeBlockSubsidy {
			return ErrFormat
		}
		if t.RecipientAddress == (identity.Address{}) || t.Amount == (monetary.Amount{}) {
			return ErrPayment
		}
	case *StakeDeposit:
		if t == nil || t.Version != Version || t.Type != TypeStakeDeposit {
			return ErrFormat
		}
		if t.Amount == (monetary.Amount{}) {
			return ErrPayment
		}
		if !ValidFee(t.Fee) {
			return ErrFee
		}
	case *GenesisIssuance:
		if t == nil || t.Version != Version || t.Type != TypeGenesisIssuance {
			return ErrFormat
		}
		if t.Amount.Units().Cmp(big.NewInt(monetary.GenesisInitialAmount)) != 0 {
			return ErrPayment
		}
	case *GenesisWithdrawal:
		if t == nil || t.Version != Version || t.Type != TypeGenesisWithdrawal {
			return ErrFormat
		}
		if t.RecipientAddress == (identity.Address{}) || !ValidPayment(t.Amount) {
			return ErrPayment
		}
	default:
		return ErrFormat
	}
	return nil
}

// CheckValidity checks that height lies within the inclusion window, which
// ends at until and covers MaxTransactionValidityBlocks heights.
func CheckValidity(height, until uint64) error {
	if height == 0 || height > until {
		return ErrValidity
	}
	if until-height >= MaxTransactionValidityBlocks {
		return ErrNotYetEligible
	}
	return nil
}

// timing returns the timestamp and expiry height. The last result is false
// for types that only exist inside a block.
func timing(tx Transaction) (uint64, uint64, bool) {
	switch t := tx.(type) {
	case *Transfer:
		return t.Timestamp, t.ValidUntilHeight, true
	case *BatchTransfer:
		return t.Timestamp, t.ValidUntilHeight, true
	case *GenesisWithdrawal:
		return t.Timestamp, t.ValidUntilHeight, true
	}
	return 0, 0, false
}

// ValidateStandalone takes the next height on the active branch.
func ValidateStandalone(tx Transaction, now, nextHeight uint64) error {
	if err := ValidateBasic(tx); err != nil {
		return err
	}
	ts, until, ok := timing(tx)
	if !ok {
		return ErrFormat
	}
	if !protocol.WithinClockLimit(ts, now) {
		return ErrTimestamp
	}
	return CheckValidity(nextHeight, until)
}

// ValidateInBlock checks tx against the creation time and height of the block
// that contains it. It does not read the local clock.
func ValidateInBlock(tx Transaction, created, height uint64) error {
	if err := ValidateBasic(tx); err != nil {
		return err
	}
	ts, until, ok := timing(tx)
	if !ok {
		return nil
	}
	if ts > created {
		return ErrTimestamp
	}
	return CheckValidity(height, until)
}
