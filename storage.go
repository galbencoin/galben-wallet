package wallet

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	api "galben.org/node/walletapi"
	"github.com/gofrs/flock"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	maxFile = 128 << 20
	// Synchronized history leaves this space for signatures and addresses.
	maxHistoryFile = maxFile - 16<<20
)

// header contains the key derivation parameters. It is stored in clear and
// authenticated together with the data.
type header struct {
	Version int
	Salt [16]byte
	Memory, Passes uint32
	Threads uint8
}

// envelope is the content of a wallet file.
type envelope struct {
	Header header
	Data []byte
}

// state is the private content of a wallet. The seed has its own encryption,
// so opening a wallet does not reveal it.
type state struct {
	Info Metadata
	Entries []Entry
	Seed []byte
	Records []Record
	// Hash belongs to the block of Height. Earlier versions do not have it.
	Height uint64
	Hash [64]byte `json:",omitzero"`
	Grants []grant
}

// freshHeader returns the version 1 parameters with a new salt.
func freshHeader() header {
	h := header{Version: 1, Memory: 64*1024, Passes: 3, Threads: 4}
	rand.Read(h.Salt[:])
	return h
}

// keys derives 64 bytes from the password. The first half encrypts the
// metadata and the second half encrypts the seed.
func (h header) keys(password []byte) ([]byte, error) {
	// Accept a single profile, so that a modified file cannot weaken it.
	if len(password) == 0 || h.Version != 1 || h.Memory != 64*1024 || h.Passes != 3 || h.Threads != 4 {
		return nil, ErrAuth
	}
	return argon2.IDKey(password, h.Salt[:], h.Passes, h.Memory, h.Threads, 64), nil
}

// seal encrypts data and prepends a random nonce. It authenticates aad
// without encrypting it.
func seal(key, data, aad []byte) ([]byte, error) {
	c, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, c.NonceSize())
	rand.Read(nonce)
	return c.Seal(nonce, nonce, data, aad), nil
}

// decrypt reverses seal. It returns ErrAuth for any damaged input.
func decrypt(key, data, aad []byte) ([]byte, error) {
	c, err := chacha20poly1305.NewX(key)
	if err != nil || len(data) < c.NonceSize()+c.Overhead() {
		return nil, ErrAuth
	}
	n := c.NonceSize()
	plain, err := c.Open(nil, data[:n], data[n:], aad)
	if err != nil {
		return nil, ErrAuth
	}
	return plain, nil
}

// readFile reads a wallet file within the size limit.
func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if len(data) > maxFile {
		return nil, ErrInvalid
	}
	return data, err
}

// publishFile is a variable so that tests can simulate a storage failure.
var publishFile = api.PublishFile

// tempPrefix identifies the temporary files of one destination.
func tempPrefix(path string) string {
	sum := sha256.Sum256([]byte(filepath.Base(path)))
	return ".glbwallet-" + hex.EncodeToString(sum[:8]) + "-"
}

// removeTemps deletes the files left by an interrupted write. The caller must
// hold the wallet lock.
func removeTemps(path string) {
	dir, prefix := filepath.Dir(path), tempPrefix(path)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), prefix) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// writeFile returns ErrUncertain if the file was published but its directory
// could not be synchronized. Other errors leave the destination unchanged.
func writeFile(path string, data []byte, create bool) error {
	published, err := publishFile(path, tempPrefix(path), data, !create)
	if published && err != nil {
		return errors.Join(ErrUncertain, err)
	}
	return err
}

// attach locks the path of a wallet and prepares an empty Wallet.
func attach(path string, cfg Config) (*Wallet, error) {
	if path == "" || cfg.Network.ChainID == [32]byte{} || cfg.Network.Genesis == [64]byte{} {
		return nil, ErrInvalid
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	lock := flock.New(path + ".lock")
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrBusy
	}
	if fi, e := os.Lstat(path); e == nil && !fi.Mode().IsRegular() {
		lock.Unlock()
		return nil, ErrInvalid
	}
	removeTemps(path)
	w := &Wallet{path: path, fileLock: lock, backend: cfg.Backend, synchronized: cfg.Synchronized}
	if cfg.Logger != nil {
		w.logger = cfg.Logger.With("component", "wallet")
	}
	return w, nil
}

// commit also publishes the state in memory after ErrUncertain, because the
// new file is already visible.
func (w *Wallet) commit(s state, h header, key []byte, create bool, limit int) error {
	if w.closed {
		return ErrLocked
	}
	// Encrypt the complete state. The header is the additional data.
	plain, err := json.Marshal(s)
	if err != nil {
		return err
	}
	defer clear(plain)
	aad, _ := json.Marshal(h)
	data, err := seal(key, plain, aad)
	if err != nil {
		return err
	}
	buf, err := json.Marshal(envelope{h, data})
	if err != nil {
		return err
	}
	if len(buf) > limit {
		return ErrFileSize
	}
	err = writeFile(w.path, buf, create)
	if err != nil && !errors.Is(err, ErrUncertain) {
		return err
	}
	if w.unsaved || s.Height != w.s.Height {
		w.unsaved, w.heightSaved = false, time.Now()
	}
	w.s, w.header, w.unsynced = s, h, err != nil
	w.publish()
	if w.unsynced {
		w.log().Warn("[wallet] Wallet file saved without confirmed durability")
	} else {
		w.log().Debug("[wallet] Wallet file saved", "bytes", len(buf), "records", len(s.Records))
	}
	return err
}

// save writes a new state with the current keys.
func (w *Wallet) save(s state) error {
	return w.commit(s, w.header, w.key, false, maxFile)
}

// confirm repeats a write whose durability is uncertain.
func (w *Wallet) confirm() error {
	if !w.unsynced {
		return nil
	}
	return w.save(w.s)
}

// Open decrypts the metadata of an existing wallet. The seed stays encrypted.
func Open(path string, password []byte, cfg Config) (*Wallet, error) {
	w, err := attach(path, cfg)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			w.Close()
		}
	}()
	raw, err := readFile(w.path)
	if err != nil {
		return nil, err
	}
	var env envelope
	if json.Unmarshal(raw, &env) != nil {
		return nil, ErrAuth
	}
	// Accept only the exact form that this code writes.
	canonical, _ := json.Marshal(env)
	if !bytes.Equal(raw, canonical) {
		return nil, ErrAuth
	}
	keys, err := env.Header.keys(password)
	if err != nil {
		return nil, err
	}
	defer clear(keys)
	aad, _ := json.Marshal(env.Header)
	plain, err := decrypt(keys[:32], env.Data, aad)
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	if json.Unmarshal(plain, &w.s) != nil || w.s.Info.DerivationVersion != derivationVersion || len(w.s.Entries) == 0 {
		return nil, ErrAuth
	}
	if w.s.Info.Network != cfg.Network {
		return nil, ErrNetwork
	}
	w.header = env.Header
	w.key = bytes.Clone(keys[:32])
	w.watch = w.s.Info.Watch
	w.publish()
	ok = true
	w.log().Debug("[wallet] Wallet file decrypted", "address_count", len(w.s.Entries), "records", len(w.s.Records), "synchronized_height", w.s.Height, "watch_only", w.watch)
	return w, nil
}

// Backup copies the encrypted file to a new path.
func (w *Wallet) Backup(path string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrLocked
	}
	raw, err := readFile(w.path)
	if err != nil {
		return err
	}
	return writeFile(path, raw, true)
}

// Authenticate checks a password without opening a session.
func (w *Wallet) Authenticate(password []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return ErrLocked
	}
	keys, err := w.header.keys(password)
	if err != nil {
		return err
	}
	defer clear(keys)
	if !bytes.Equal(keys[:32], w.key) {
		return ErrAuth
	}
	return nil
}

// ChangePassword encrypts the wallet with a new salt and password.
func (w *Wallet) ChangePassword(old, password []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || len(password) == 0 {
		return ErrInvalid
	}
	previous, err := w.header.keys(old)
	if err != nil {
		return err
	}
	defer clear(previous)
	// The metadata key is derived from the password, so it proves the old
	// one.
	if !bytes.Equal(previous[:32], w.key) {
		return ErrAuth
	}
	h := freshHeader()
	keys, err := h.keys(password)
	if err != nil {
		return err
	}
	defer clear(keys)
	s := w.s
	// The seed needs the other half of the derived keys.
	if !s.Info.Watch {
		seed, err := decrypt(previous[32:], s.Seed, s.Info.ID[:])
		if err != nil {
			return err
		}
		defer clear(seed)
		s.Seed, err = seal(keys[32:], seed, s.Info.ID[:])
		if err != nil {
			return err
		}
	}
	err = w.commit(s, h, keys[:32], false, maxFile)
	if err != nil && !errors.Is(err, ErrUncertain) {
		return err
	}
	// The new file is already in place, even if its durability is uncertain.
	copy(w.key, keys[:32])
	w.session.Lock()
	defer w.session.Unlock()
	w.lock()
	return err
}
