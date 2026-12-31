package wallet

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	api "galben.org/node/walletapi"
	"github.com/gofrs/flock"
)

// Wallet is an open wallet file. It must not be copied.
//
// The mu mutex protects the file and the stored state, and it is held during
// backend calls. The session mutex protects the seed and is held only for
// short periods, so Lock takes effect immediately.
type Wallet struct {
	mu sync.Mutex
	path string
	fileLock *flock.Flock
	backend Backend
	header header
	s state
	key []byte
	// unsynced means that the visible file may not survive a power loss.
	unsynced bool
	// closed changes with both mutexes held. Either one protects a read.
	closed bool
	// watch never changes after the wallet is created or opened.
	watch bool
	logger *slog.Logger

	// session protects the fields below. Lock it after mu, never before.
	session sync.Mutex
	seed []byte
	mode Mode
	timer *time.Timer
	// The monotonic clock of deadline can stop while the computer sleeps.
	// wall holds the same instant without a monotonic reading.
	deadline, wall time.Time
	policy StakePolicy
	locks uint64
}

// Create returns the phrase together with ErrUncertain, because the new file
// already exists.
func Create(path string, password []byte, cfg Config) (*Wallet, string, error) {
	phrase, err := generate()
	if err != nil {
		return nil, "", err
	}
	w, err := Restore(path, password, cfg, phrase)
	if errors.Is(err, ErrUncertain) {
		return nil, phrase, err
	}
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

// CreateWatchOnly stores public addresses without any seed.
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

// create writes a new wallet file. A nil seed creates a watch-only wallet.
func create(path string, password []byte, cfg Config, entries []Entry, seed []byte) (*Wallet, error) {
	if len(entries) == 0 || len(password) == 0 {
		return nil, ErrInvalid
	}
	w, err := attach(path, cfg)
	if err != nil {
		return nil, err
	}
	// Release the lock file if the creation fails.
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
	w.watch = s.Info.Watch
	if err = w.commit(s, h, w.key, true, maxFile); err != nil {
		return nil, err
	}
	done = true
	w.log().Debug("[wallet] Wallet created", "address_count", len(entries), "watch_only", w.watch, "creation_height", cfg.CreationHeight)
	return w, nil
}

// lockCount identifies the calls to Lock before an unlock starts.
func (w *Wallet) lockCount() uint64 {
	w.session.Lock()
	defer w.session.Unlock()
	return w.locks
}

// unlock fails if Lock was called after the caller read locks.
func (w *Wallet) unlock(password []byte, duration time.Duration, mode Mode, policy StakePolicy, locks uint64) error {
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
	// Decrypting the seed also proves that the password is correct.
	seed, err := decrypt(keys[32:], w.s.Seed, w.s.Info.ID[:])
	if err != nil {
		return err
	}
	w.session.Lock()
	defer w.session.Unlock()
	if w.locks != locks {
		clear(seed)
		return ErrLocked
	}
	w.lock()
	w.mode, w.seed, w.policy = mode, seed, policy
	w.deadline = time.Now().Add(duration)
	w.wall = w.deadline.Round(0)
	w.timer = time.AfterFunc(duration, w.expire)
	w.log().Debug("[wallet] Session unlocked", "staking_only", mode == StakingOnly, "timeout", duration.Round(time.Second))
	return nil
}

// Unlock opens a full session with the given duration.
func (w *Wallet) Unlock(password []byte, duration time.Duration) error {
	locks := w.lockCount()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unlock(password, duration, Unlocked, StakePolicy{}, locks)
}

// lock clears the session. The caller must hold session.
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

// expire runs when the timer fires.
func (w *Wallet) expire() { w.current() }

// current returns the mode after checking the expiry of the session.
func (w *Wallet) current() Mode {
	w.session.Lock()
	defer w.session.Unlock()
	return w.check()
}

// check locks an expired session. The caller must hold session.
func (w *Wallet) check() Mode {
	if w.closed {
		return Locked
	}
	if w.watch {
		return WatchOnly
	}
	if w.mode != Locked && (!time.Now().Before(w.deadline) || !time.Now().Round(0).Before(w.wall) || (w.mode == StakingOnly && !time.Now().Before(w.policy.ExpiresAt))) {
		w.lock()
		w.log().Debug("[wallet] Session expired")
	}
	return w.mode
}

// Mode returns the current capability of the wallet.
func (w *Wallet) Mode() Mode { return w.current() }

// Lock does not wait for other operations. They cannot start another
// signature, and an unlock in progress fails.
func (w *Wallet) Lock() {
	w.session.Lock()
	defer w.session.Unlock()
	w.locks++
	w.lock()
}

// Close locks the wallet, clears its keys and releases the file. It can be
// called again.
func (w *Wallet) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.session.Lock()
	w.lock()
	w.closed = true
	w.session.Unlock()
	clear(w.key)
	w.s = state{}
	return w.fileLock.Unlock()
}

// Info returns the public metadata.
func (w *Wallet) Info() Metadata {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.s.Info
}

// Addresses returns a copy of the stored addresses.
func (w *Wallet) Addresses() []Entry {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.s.Entries)
}

// entry derives an address from an explicit seed.
func entry(seed []byte, n Network, index uint64) (Entry, error) {
	key, err := derive(seed, n, index)
	if err != nil {
		return Entry{}, err
	}
	return keyEntry(key, index)
}

// keyEntry builds the entry of a derived key.
func keyEntry(key *api.PrivateKey, index uint64) (Entry, error) {
	address, err := api.Encode(api.AddressOf(key.PublicKey()))
	return Entry{Index: index, Address: address}, err
}

// derive uses a copy of the seed, so Lock never waits for this work.
func (w *Wallet) derive(index uint64, staking bool) (*api.PrivateKey, error) {
	w.session.Lock()
	if mode := w.check(); mode != Unlocked && !(staking && mode == StakingOnly) {
		w.session.Unlock()
		return nil, ErrLocked
	}
	seed := bytes.Clone(w.seed)
	w.session.Unlock()
	defer clear(seed)
	return derive(seed, w.s.Info.Network, index)
}

// entry derives an address with the seed of the session.
func (w *Wallet) entry(index uint64) (Entry, error) {
	key, err := w.derive(index, false)
	if err != nil {
		return Entry{}, err
	}
	return keyEntry(key, index)
}

// NewAddress derives the next address and stores it.
func (w *Wallet) NewAddress(label string) (Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current() != Unlocked {
		return Entry{}, ErrLocked
	}
	// Assigning the state copies the slice headers. Clone each slice before
	// changing its elements.
	s := w.s
	e, err := w.entry(s.Info.NextAddressIndex)
	if err != nil {
		return Entry{}, err
	}
	e.Label = label
	s.Entries = append(slices.Clone(s.Entries), e)
	s.Info.NextAddressIndex++
	if err = w.save(s); err != nil {
		return Entry{}, err
	}
	w.log().Debug("[wallet] Address added", "address_count", len(s.Entries))
	return e, nil
}

// SetAddress changes the label and the archived mark of an address.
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

// signer returns the key of an owned address.
func (w *Wallet) signer(address string) (*api.PrivateKey, error) {
	if mode := w.current(); mode != Unlocked && mode != StakingOnly {
		return nil, ErrLocked
	}
	for _, e := range w.s.Entries {
		if e.Address == address {
			sk, err := w.derive(e.Index, true)
			if err != nil {
				return nil, err
			}
			// Confirm that the derived key belongs to the stored address.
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
