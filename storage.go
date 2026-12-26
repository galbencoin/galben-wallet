package wallet

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const maxFile = 128 << 20

type header struct {
	Version int
	Salt [16]byte
	Memory, Passes uint32
	Threads uint8
}

type envelope struct {
	Header header
	Data []byte
}

type state struct {
	Info Metadata
	Entries []Entry
	Seed []byte
	Records []Record
	Height uint64
	Grants []grant
}

func freshHeader() header {
	h := header{Version: 1, Memory: 64*1024, Passes: 3, Threads: 4}
	rand.Read(h.Salt[:])
	return h
}

func (h header) keys(password []byte) ([]byte, error) {
	if len(password) == 0 || h.Version != 1 || h.Memory != 64*1024 || h.Passes != 3 || h.Threads != 4 {
		return nil, ErrAuth
	}
	return argon2.IDKey(password, h.Salt[:], h.Passes, h.Memory, h.Threads, 64), nil
}

func seal(key, data, aad []byte) ([]byte, error) {
	c, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, c.NonceSize())
	rand.Read(nonce)
	return c.Seal(nonce, nonce, data, aad), nil
}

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

func writeFile(path string, data []byte, create bool) error {
	if len(data) > maxFile {
		return errors.New("wallet exceeds file size limit")
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".glbwallet-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if create {
		err = os.Link(f.Name(), path)
	} else {
		err = os.Rename(f.Name(), path)
	}
	if err == nil {
		if d, e := os.Open(dir); e == nil {
			_ = d.Sync()
			_ = d.Close()
		}
	}
	return err
}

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
	return &Wallet{path: path, fileLock: lock, backend: cfg.Backend}, nil
}

func (w *Wallet) commit(s state, h header, key []byte, create bool) error {
	if w.closed {
		return ErrLocked
	}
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
	if err = writeFile(w.path, buf, create); err != nil {
		return err
	}
	w.s, w.header = s, h
	return nil
}

func (w *Wallet) save(s state) error {
	return w.commit(s, w.header, w.key, false)
}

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
	ok = true
	return w, nil
}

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
	if err = w.commit(s, h, keys[:32], false); err != nil {
		return err
	}
	copy(w.key, keys[:32])
	w.lock()
	return nil
}
