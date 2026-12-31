package transaction

import (
	"encoding/binary"
	"errors"

	"galben.org/node/internal/crypto"
	"galben.org/node/internal/identity"
	"galben.org/node/internal/protocol"
)

// Context contains the external fields needed by sections 4.2 through 4.7.
type Context struct {
	ChainID             [protocol.ChainIDSize]byte
	PreviousBlockHash   [64]byte
	PublicKey           identity.PublicKey
	ActivationTimestamp uint64
}

// ErrUnsigned reports an operation type that carries no signature.
var ErrUnsigned = errors.New("transaction does not use a signature")

// signature returns the signature field of tx, or nil for unsigned types. The
// pointer lets Sign write the result in place.
func signature(tx Transaction) *identity.Signature {
	switch t := tx.(type) {
	case *Transfer:
		return &t.Signature
	case *BatchTransfer:
		return &t.Signature
	case *StakeDeposit:
		return &t.Signature
	}
	return nil
}

// transactionData returns the canonical encoding without the signature. This
// is the part covered by identifiers and signatures.
func transactionData(tx Transaction) ([]byte, error) {
	wire, err := Marshal(tx)
	if err != nil {
		return nil, err
	}
	if signature(tx) != nil {
		wire = wire[:len(wire)-identity.SignatureSize]
	}
	return wire, nil
}

// signingData builds the message to sign and selects its signing context. The
// chain ID prevents replay on another network. Stake deposits also commit to
// the parent block and the producer key.
func (c *Context) signingData(tx Transaction, data []byte) ([]byte, string) {
	msg := append([]byte(nil), c.ChainID[:]...)
	domain := identity.MonetaryTransferContext
	if tx.TypeCode() == TypeStakeDeposit {
		msg = append(msg, c.PreviousBlockHash[:]...)
		msg = append(msg, c.PublicKey[:]...)
		domain = identity.StakeDepositContext
	}
	return append(msg, data...), domain
}

// SigningData returns the message and context that Sign and Verify use. An
// external signer can use it to sign without access to this package's keys.
func (c *Context) SigningData(tx Transaction) ([]byte, string, error) {
	data, err := transactionData(tx)
	if err != nil {
		return nil, "", err
	}
	if signature(tx) == nil {
		return nil, "", ErrUnsigned
	}
	msg, domain := c.signingData(tx, data)
	return msg, domain, nil
}

// hash calculates the transaction identifier from data that excludes the
// signature.
func (c *Context) hash(tx Transaction, data []byte) [HashSize]byte {
	var msg []byte
	switch tx.TypeCode() {
	case TypeFeePayment, TypeBlockSubsidy:
		// Rewards have no unique fields of their own. The activation time
		// keeps their identifiers different in each block.
		msg = binary.BigEndian.AppendUint64(data, c.ActivationTimestamp)
	case TypeGenesisIssuance, TypeGenesisWithdrawal:
		msg = append(c.ChainID[:], data...)
	default:
		msg, _ = c.signingData(tx, data)
		if tx.TypeCode() == TypeStakeDeposit {
			// The signature cannot include the activation time, because it is
			// not known until the block is built.
			msg = binary.BigEndian.AppendUint64(msg, c.ActivationTimestamp)
		}
	}
	return crypto.SHA3Sum384(msg)
}

// Hash returns the SHA3-384 identifier of tx in this context.
func (c *Context) Hash(tx Transaction) ([HashSize]byte, error) {
	data, err := transactionData(tx)
	if err != nil {
		return [HashSize]byte{}, err
	}
	return c.hash(tx, data), nil
}

// MerkleData inserts the identifier before the signature, if present.
func (c *Context) MerkleData(tx Transaction) ([]byte, error) {
	data, err := transactionData(tx)
	if err != nil {
		return nil, err
	}
	id := c.hash(tx, data)
	data = append(data, id[:]...)
	if sig := signature(tx); sig != nil {
		data = append(data, sig[:]...)
	}
	return data, nil
}

// matchesKey reports whether tx declares key as its sender.
func matchesKey(tx Transaction, key identity.PublicKey) bool {
	switch t := tx.(type) {
	case *Transfer:
		return t.SenderPublicKey == key
	case *BatchTransfer:
		return t.SenderPublicKey == key
	case *StakeDeposit:
		return t.SenderPublicKey == key
	}
	return false
}

// Sign signs tx with key and stores the signature in it. It leaves tx
// unchanged if the key does not belong to the declared sender.
func (c *Context) Sign(tx Transaction, key *identity.PrivateKey) error {
	msg, domain, err := c.SigningData(tx)
	if err != nil {
		return err
	}
	sig, err := key.Sign(msg, domain)
	if err != nil {
		return err
	}
	if !matchesKey(tx, key.PublicKey()) {
		return identity.ErrSignature
	}
	*signature(tx) = sig
	return nil
}

// Verify checks that the supplied key matches the key carried by the transaction.
func (c *Context) Verify(tx Transaction, key identity.PublicKey) error {
	msg, domain, err := c.SigningData(tx)
	if err != nil {
		return err
	}
	if !matchesKey(tx, key) {
		return identity.ErrSignature
	}
	return identity.Verify(key, msg, domain, *signature(tx))
}
