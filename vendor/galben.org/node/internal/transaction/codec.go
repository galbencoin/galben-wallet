package transaction

import (
	"encoding/binary"
	"errors"
	"io"
	"slices"

	"galben.org/node/internal/identity"
	"galben.org/node/internal/protocol"
)

// ErrFormat reports an encoding or structure that no valid transaction can
// have.
var ErrFormat = errors.New("invalid transaction format")

// Batch counts are checked before allocating any recipient storage.
func batchSize(base, count int) (int, error) {
	if count < MinBatchRecipients || count > MaxRecipientsPerTransaction {
		return 0, ErrFormat
	}
	return base + count*RecipientSize, nil
}

// wireSize returns the full encoded size from the first bytes of data. Only
// batch transfers have a variable size, given by their recipient count.
func wireSize(data []byte) (int, error) {
	if len(data) < PrefixSize {
		return 0, io.ErrUnexpectedEOF
	}
	if data[0] != Version {
		return 0, ErrFormat
	}
	switch data[1] {
	case TypeTransfer:
		return TransferSize, nil
	case TypeFeePayment, TypeBlockSubsidy:
		return RewardPaymentSize, nil
	case TypeStakeDeposit:
		return StakeDepositSize, nil
	case TypeGenesisIssuance:
		return GenesisIssuanceSize, nil
	case TypeGenesisWithdrawal:
		return GenesisWithdrawalSize, nil
	case TypeBatchTransfer:
		base, offset := BatchTransferBaseSize, PrefixSize+TimestampSize+ValidUntilHeightSize+identity.PublicKeySize

		if len(data) < offset+RecipientCountSize {
			return 0, io.ErrUnexpectedEOF
		}
		return batchSize(base, int(binary.BigEndian.Uint16(data[offset:])))
	default:
		return 0, ErrFormat
	}
}

// The large types avoid encoding/binary, which visits arrays byte by byte
// through reflection. TestWireVectors fixes the order of the fields.
func appendTransfer(t *Transfer) []byte {
	e := append(slices.Grow(protocol.Encoder(nil), TransferSize), t.Version, t.Type)
	e.Uint64(t.Timestamp)
	e.Uint64(t.ValidUntilHeight)
	e = append(e, t.SenderPublicKey[:]...)
	e = append(e, t.RecipientAddress[:]...)
	e = append(e, t.Amount[:]...)
	e = append(e, t.Fee[:]...)
	return append(e, t.Signature[:]...)
}

// appendStakeDeposit encodes the fields of a stake deposit in wire order.
func appendStakeDeposit(t *StakeDeposit) []byte {
	e := append(slices.Grow(protocol.Encoder(nil), StakeDepositSize), t.Version, t.Type)
	e = append(e, t.SenderPublicKey[:]...)
	e = append(e, t.Amount[:]...)
	e = append(e, t.Fee[:]...)
	return append(e, t.Signature[:]...)
}

// appendBatch encodes a batch transfer, with the count before the recipients.
func appendBatch(sender []byte, kind uint8, ts, until uint64, recipients []Recipient, fee, sig []byte) []byte {
	e := append(slices.Grow(protocol.Encoder(nil), BatchTransferBaseSize+len(recipients)*RecipientSize), Version, kind)
	e.Uint64(ts)
	e.Uint64(until)
	e = append(e, sender...)
	e.Uint16(uint16(len(recipients)))
	for i := range recipients {
		e = append(e, recipients[i].RecipientAddress[:]...)
		e = append(e, recipients[i].Amount[:]...)
	}
	e = append(e, fee...)
	return append(e, sig...)
}

// Marshal encodes the complete transaction, including any signature.
func Marshal(tx Transaction) ([]byte, error) {
	if err := ValidateBasic(tx); err != nil {
		return nil, err
	}
	switch t := tx.(type) {
	case *Transfer:
		return appendTransfer(t), nil
	case *StakeDeposit:
		return appendStakeDeposit(t), nil
	case *BatchTransfer:
		return appendBatch(t.SenderPublicKey[:], t.Type, t.Timestamp, t.ValidUntilHeight, t.Recipients, t.Fee[:], t.Signature[:]), nil
	default:
		// The remaining types are small, so reflection has little cost here.
		return binary.Append(nil, binary.BigEndian, tx)
	}
}

// readTransfer and readStakeDeposit receive the same kind of frame as
// readBatch and copy every field, so the result never aliases the input.
func readTransfer(data []byte, t *Transfer) {
	t.Version, t.Type = data[0], data[1]
	t.Timestamp = binary.BigEndian.Uint64(data[PrefixSize:])
	t.ValidUntilHeight = binary.BigEndian.Uint64(data[PrefixSize+TimestampSize:])
	data = data[PrefixSize+TimestampSize+ValidUntilHeightSize:]
	data = data[copy(t.SenderPublicKey[:], data):]
	data = data[copy(t.RecipientAddress[:], data):]
	data = data[copy(t.Amount[:], data):]
	data = data[copy(t.Fee[:], data):]
	copy(t.Signature[:], data)
}

// readStakeDeposit decodes a stake deposit from an exact frame.
func readStakeDeposit(data []byte, t *StakeDeposit) {
	t.Version, t.Type = data[0], data[1]
	data = data[PrefixSize:]
	data = data[copy(t.SenderPublicKey[:], data):]
	data = data[copy(t.Amount[:], data):]
	data = data[copy(t.Fee[:], data):]
	copy(t.Signature[:], data)
}

// readBatch receives an exact, preflighted frame from DecodePrefix.
func readBatch(data, sender, fee, sig []byte) (uint64, uint64, []Recipient) {
	ts := binary.BigEndian.Uint64(data[PrefixSize:])
	until := binary.BigEndian.Uint64(data[PrefixSize+TimestampSize:])
	data = data[PrefixSize+TimestampSize+ValidUntilHeightSize:]
	copy(sender, data)
	data = data[len(sender):]
	count := binary.BigEndian.Uint16(data)
	data = data[RecipientCountSize:]
	recipients := make([]Recipient, count)
	for i := range recipients {
		copy(recipients[i].RecipientAddress[:], data)
		copy(recipients[i].Amount[:], data[identity.AddressSize:])
		data = data[RecipientSize:]
	}
	copy(fee, data)
	copy(sig, data[len(fee):])
	return ts, until, recipients
}

// PrefixLen returns the encoded size of the first transaction without decoding
// or validating its fields. It fails if data does not contain that many bytes.
func PrefixLen(data []byte) (int, error) {
	n, err := wireSize(data)
	if err != nil {
		return 0, err
	}
	if n > len(data) {
		return 0, io.ErrUnexpectedEOF
	}
	return n, nil
}

// DecodePrefix consumes one entry from a block body without a length prefix.
func DecodePrefix(data []byte) (Transaction, int, error) {
	n, err := wireSize(data)
	if err != nil {
		return nil, 0, err
	}
	if n > len(data) {
		return nil, 0, io.ErrUnexpectedEOF
	}
	data = data[:n]
	// Allocate the concrete type before filling in its fields.
	var tx Transaction
	switch data[1] {
	case TypeTransfer:
		tx = &Transfer{}
	case TypeFeePayment:
		tx = &FeePayment{}
	case TypeBlockSubsidy:
		tx = &BlockSubsidy{}
	case TypeStakeDeposit:
		tx = &StakeDeposit{}
	case TypeGenesisIssuance:
		tx = &GenesisIssuance{}
	case TypeGenesisWithdrawal:
		tx = &GenesisWithdrawal{}
	case TypeBatchTransfer:
		tx = &BatchTransfer{Version: Version, Type: TypeBatchTransfer}
	}
	switch t := tx.(type) {
	case *Transfer:
		readTransfer(data, t)
	case *StakeDeposit:
		readStakeDeposit(data, t)
	case *BatchTransfer:
		t.Timestamp, t.ValidUntilHeight, t.Recipients = readBatch(data, t.SenderPublicKey[:], t.Fee[:], t.Signature[:])
		t.RecipientCount = uint16(len(t.Recipients))
	default:
		if _, err := binary.Decode(data, binary.BigEndian, tx); err != nil {
			return nil, 0, err
		}
	}
	if err := ValidateBasic(tx); err != nil {
		return nil, 0, err
	}
	return tx, n, nil
}

// Unmarshal decodes exactly one transaction and rejects trailing bytes.
func Unmarshal(data []byte) (Transaction, error) {
	tx, n, err := DecodePrefix(data)
	if err != nil {
		return nil, err
	}
	if n != len(data) {
		return nil, protocol.ErrTrailingData
	}
	return tx, nil
}
