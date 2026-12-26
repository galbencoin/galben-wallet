package wallet

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"slices"
	"sync"
	"time"

	api "galben.org/node/walletapi"
	"github.com/gofrs/flock"
)

type Wallet struct {
	mu sync.Mutex
	path string
	fileLock *flock.Flock
	backend Backend
	header header
	s state
	key, seed []byte
	closed bool
	mode Mode
	timer *time.Timer
	deadline time.Time
	policy StakePolicy
}

func Create(path string, password []byte, cfg Config) (*Wallet, string, error) {
	phrase, err := generate()
	if err != nil {
		return nil, "", err
	}
	w, err := Restore(path, password, cfg, phrase)
	if err != nil {
		return nil, "", err
	}
	return w, phrase, nil
}

// Restore reconstructs index zero. Call Discover to recover additional addresses.
func Restore(path string, password []byte, cfg Config, phrase string) (*Wallet, error) {
	seed, err := master(phrase)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	first, err := entry(seed, cfg.Network, 0)
	if err != nil {
		return nil, err
	}
	return create(path, password, cfg, []Entry{first}, seed)
}

func CreateWatchOnly(path string, password []byte, cfg Config, addresses []string) (*Wallet, error) {
	entries := make([]Entry, 0, len(addresses))
	seen := make(map[string]bool)
	for _, address := range addresses {
		if _, err := api.Decode(address); err != nil || seen[address] {
			return nil, ErrInvalid
		}
		seen[address] = true
		entries = append(entries, Entry{Index: uint64(len(entries)), Address: address})
	}
	return create(path, password, cfg, entries, nil)
}

func create(path string, password []byte, cfg Config, entries []Entry, seed []byte) (*Wallet, error) {
	if len(entries) == 0 || len(password) == 0 {
		return nil, ErrInvalid
	}
	w, err := attach(path, cfg)
	if err != nil {
		return nil, err
	}
	done := false
	defer func() {
		if !done {
			w.Close()
		}
	}()
	h := freshHeader()
	keys, err := h.keys(password)
	if err != nil {
		return nil, err
	}
	defer clear(keys)
	s := state{Entries: entries}
	s.Info = Metadata{Network: cfg.Network, CreationHeight: cfg.CreationHeight, CreatedAt: time.Now().Unix(),
		NextAddressIndex: uint64(len(entries)), DerivationVersion: derivationVersion, Watch: seed == nil}
	rand.Read(s.Info.ID[:])
	if seed != nil {
		s.Seed, err = seal(keys[32:], seed, s.Info.ID[:])
		if err != nil {
			return nil, err
		}
	}
	w.key = bytes.Clone(keys[:32])
	if err = w.commit(s, h, w.key, true); err != nil {
		return nil, err
	}
	done = true
	return w, nil
}

func (w *Wallet) unlock(password []byte, duration time.Duration, mode Mode) error {
	if w.closed || w.s.Info.Watch || duration < 0 {
		return ErrLocked
	}
	if duration == 0 {
		duration = DefaultUnlockTimeout
	}
	keys, err := w.header.keys(password)
	if err != nil {
		return err
	}
	defer clear(keys)
	seed, err := decrypt(keys[32:], w.s.Seed, w.s.Info.ID[:])
	if err != nil {
		return err
	}
	w.lock()
	w.mode, w.seed = mode, seed
	w.deadline = time.Now().Add(duration)
	w.timer = time.AfterFunc(duration, w.expire)
	return nil
}

func (w *Wallet) Unlock(password []byte, duration time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unlock(password, duration, Unlocked)
}

func (w *Wallet) lock() {
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	clear(w.seed)
	w.seed = nil
	w.mode = Locked
	w.policy = StakePolicy{}
}

func (w *Wallet) expire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.current()
}

func (w *Wallet) current() Mode {
	if w.closed {
		return Locked
	}
	if w.s.Info.Watch {
		return WatchOnly
	}
	if w.mode != Locked && (!time.Now().Before(w.deadline) || (w.mode == StakingOnly && !time.Now().Before(w.policy.ExpiresAt))) {
		w.lock()
	}
	return w.mode
}

func (w *Wallet) Mode() Mode {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.current()
}

func (w *Wallet) Lock() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lock()
}

func (w *Wallet) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.lock()
	clear(w.key)
	w.closed = true
	w.s = state{}
	return w.fileLock.Unlock()
}

func (w *Wallet) Info() Metadata {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.s.Info
}

func (w *Wallet) Addresses() []Entry {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.s.Entries)
}

func entry(seed []byte, n Network, index uint64) (Entry, error) {
	key, err := derive(seed, n, index)
	if err != nil {
		return Entry{}, err
	}
	address, err := api.Encode(api.AddressOf(key.PublicKey()))
	return Entry{Index: index, Address: address}, err
}

func (w *Wallet) NewAddress(label string) (Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current() != Unlocked {
		return Entry{}, ErrLocked
	}
	s := w.s
	e, err := entry(w.seed, s.Info.Network, s.Info.NextAddressIndex)
	if err != nil {
		return Entry{}, err
	}
	e.Label = label
	s.Entries = append(slices.Clone(s.Entries), e)
	s.Info.NextAddressIndex++
	if err = w.save(s); err != nil {
		return Entry{}, err
	}
	return e, nil
}

func (w *Wallet) SetAddress(index uint64, label string, archived bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.s
	if index >= uint64(len(s.Entries)) {
		return ErrInvalid
	}
	s.Entries = slices.Clone(s.Entries)
	s.Entries[index].Label, s.Entries[index].Archived = label, archived
	return w.save(s)
}

func (w *Wallet) signer(address string) (*api.PrivateKey, error) {
	if w.current() != Unlocked && w.mode != StakingOnly {
		return nil, ErrLocked
	}
	for _, e := range w.s.Entries {
		if e.Address == address {
			sk, err := derive(w.seed, w.s.Info.Network, e.Index)
			if err != nil {
				return nil, err
			}
			a, err := api.Encode(api.AddressOf(sk.PublicKey()))
			if err != nil || a != address {
				return nil, ErrAuth
			}
			return sk, nil
		}
	}
	return nil, ErrInvalid
}

// Format suppresses seed and storage key material in ordinary formatted logs.
func (w *Wallet) Format(f fmt.State, verb rune) { _, _ = f.Write([]byte("[redacted wallet]")) }
