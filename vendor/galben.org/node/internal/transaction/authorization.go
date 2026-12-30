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

var ErrUnsigned = errors.New("transaction does not use a signature")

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

func (c *Context) hash(tx Transaction, data []byte) [HashSize]byte {
	var msg []byte
	switch tx.TypeCode() {
	case TypeFeePayment, TypeBlockSubsidy:
		msg = binary.BigEndian.AppendUint64(data, c.ActivationTimestamp)
	case TypeGenesisIssuance, TypeGenesisWithdrawal:
		msg = append(c.ChainID[:], data...)
	default:
		msg, _ = c.signingData(tx, data)
		if tx.TypeCode() == TypeStakeDeposit {
			msg = binary.BigEndian.AppendUint64(msg, c.ActivationTimestamp)
		}
	}
	return crypto.SHA3Sum384(msg)
}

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
