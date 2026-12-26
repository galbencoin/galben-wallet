package wallet

import (
	"crypto/hkdf"
	"crypto/sha512"
	"encoding/binary"
	"strings"

	"galben.org/node/walletapi"
	"github.com/tyler-smith/go-bip39"
)

const derivationVersion = 1

// GenerateMnemonic generates a 24-word BIP39 recovery phrase. Save it
// privately before calling Restore; never log it.
func GenerateMnemonic() (string, error) { return generate() }

func generate() (string, error) {
	entropy, err := bip39.NewEntropy(256)
	if err != nil {
		return "", err
	}
	defer clear(entropy)
	return bip39.NewMnemonic(entropy)
}

func master(phrase string) ([]byte, error) {
	words := strings.Fields(phrase)
	phrase = strings.Join(words, " ")
	if len(words) != 24 || !bip39.IsMnemonicValid(phrase) {
		return nil, ErrInvalid
	}
	return bip39.NewSeed(phrase, ""), nil
}

func child(seed []byte, n Network, index uint64) ([walletapi.SeedSize]byte, error) {
	var out [walletapi.SeedSize]byte
	info := binary.BigEndian.AppendUint64([]byte("GALBEN_WALLET_MLDSA87_V1"), index)
	raw, err := hkdf.Key(sha512.New, seed, n.ChainID[:], string(info), len(out))
	if err != nil {
		return out, err
	}
	copy(out[:], raw)
	clear(raw)
	return out, nil
}

func derive(seed []byte, n Network, index uint64) (*walletapi.PrivateKey, error) {
	raw, err := child(seed, n, index)
	if err != nil {
		return nil, err
	}
	defer clear(raw[:])
	return walletapi.Key(raw), nil
}
