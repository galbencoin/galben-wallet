package wallet

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	api "galben.org/node/walletapi"
	"github.com/gofrs/flock"
)

// Wallet is an open wallet file. It must not be copied.
//
// Queries read the published view and take no mutex. The mu mutex protects the
// file and the stored state, and only short changes hold it. A scan of the
// chain holds syncMu instead, so it delays nothing but another scan. The
// session mutex protects the seeds and is held only for short periods, so Lock
// takes effect immediately.
type Wallet struct {
	mu sync.Mutex
	path string
	fileLock *flock.Flock
	backend Backend
	synchronized func() bool
	header header
	s state
	published atomic.Pointer[view]
	key []byte
	// unsynced means that the visible file may not survive a power loss.
	unsynced bool
	// unsaved means that the file has an earlier height than the state.
	unsaved bool
	// heightSaved is the last time that the file received another height.
	heightSaved time.Time
	// closed changes with both mutexes held. Either one protects a read.
	closed bool
	// watch never changes after the wallet is created or opened.
	watch bool
	logger *slog.Logger

	// syncMu serializes the scans and protects scanned, which contains the
	// addresses whose history is complete up to the stored height. Lock it
	// before mu. closing ends a scan in progress.
	syncMu sync.Mutex
	scanned map[string]bool
	closing atomic.Bool

	// session protects the fields below. Lock it after mu, never before.
	// The embedded session can sign anything. The staking one can only sign
	// what its policy allows, and each one expires on its own.
	session sync.Mutex
	openSession
	staking openSession
	policy StakePolicy
	locks uint64
}

// openSession holds the seed of an unlocked wallet until it expires.
type openSession struct {
	seed []byte
	timer *time.Timer
	// The monotonic clock of deadline can stop while the computer sleeps.
	// wall holds the same instant without a monotonic reading.
	deadline, wall time.Time
}

// expired reports whether an open session has reached its end.
func (s *openSession) expired() bool {
	return s.seed != nil && (!time.Now().Before(s.deadline) || !time.Now().Round(0).Before(s.wall))
}

// close clears the seed.
func (s *openSession) close() {
	if s.timer != nil {
		s.timer.Stop()
	}
	clear(s.seed)
	*s = openSession{}
}

// view is an immutable copy of the stored state. Every change of the state
// clones the slices that it modifies, so both can share the rest.
type view struct {
	state
	// These values are calculated at most once.
	order func() []Record
	owned func() map[string]bool
}

// publish makes the stored state visible to the queries. The caller holds mu.
func (w *Wallet) publish() {
	s := w.s
	w.published.Store(&view{s, sync.OnceValue(func() []Record { return historyOrder(s.Records) }), sync.OnceValue(s.addresses)})
}

// view returns the last published state.
func (w *Wallet) view() *view {
	if v := w.published.Load(); v != nil {
		return v
	}
	return &view{order: func() []Record { return nil }, owned: func() map[string]bool { return nil }}
}

// Create returns the phrase together with ErrUncertain, because the new file
// already exists.
func Create(path string, password []byte, cfg Config) (*Wallet, string, error) {
	phrase, err := generate()
	if err != nil {
		return nil, "", err
	}
	w, err := CreateFromMnemonic(path, password, cfg, phrase)
	if errors.Is(err, ErrUncertain) {
		return nil, phrase, err
	}
	if err != nil {
		return nil, "", err
	}
	return w, phrase, nil
}

// CreateFromMnemonic creates a wallet with a phrase that GenerateMnemonic has
// just returned. Use Restore for any other phrase, because it may have a
// history.
func CreateFromMnemonic(path string, password []byte, cfg Config, phrase string) (*Wallet, error) {
	return fromMnemonic(path, password, cfg, phrase, false)
}

// Restore reconstructs index zero. Call Discover to recover additional addresses.
func Restore(path string, password []byte, cfg Config, phrase string) (*Wallet, error) {
	return fromMnemonic(path, password, cfg, phrase, true)
}

// fromMnemonic creates a wallet with the first address of a phrase.
func fromMnemonic(path string, password []byte, cfg Config, phrase string, restored bool) (*Wallet, error) {
	seed, err := master(phrase)
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	first, err := entry(seed, cfg.Network, 0)
	if err != nil {
		return nil, err
	}
	return create(path, password, cfg, []Entry{first}, seed, restored)
}

// CreateWatchOnly stores public addresses without any seed.
func CreateWatchOnly(path string, password []byte, cfg Config, addresses []string) (*Wallet, error) {
	entries := make([]Entry, 0, len(addresses))
	seen := make(map[string]bool)
	for _, address := range addresses {
		if _, err := api.Decode(address); err != nil || seen[address] {
			return nil, ErrAddress
		}
		seen[address] = true
		entries = append(entries, Entry{Index: uint64(len(entries)), Address: address})
	}
	return create(path, password, cfg, entries, nil, false)
}

// create writes a new wallet file. A nil seed creates a watch-only wallet.
func create(path string, password []byte, cfg Config, entries []Entry, seed []byte, restored bool) (*Wallet, error) {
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
		NextAddressIndex: uint64(len(entries)), DerivationVersion: derivationVersion, Watch: seed == nil, DiscoveryPending: restored}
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
	// Replace only the session of the same kind.
	target := &w.openSession
	if mode == StakingOnly {
		target, w.policy = &w.staking, policy
	}
	target.close()
	deadline := time.Now().Add(duration)
	*target = openSession{seed, time.AfterFunc(duration, w.expire), deadline, deadline.Round(0)}
	w.log().Debug("[wallet] Session unlocked", "staking_only", mode == StakingOnly, "timeout", duration.Round(time.Second))
	return nil
}

// Unlock opens a full session with the given duration. It does not change a
// staking session, so sending a payment does not stop an automatic producer.
func (w *Wallet) Unlock(password []byte, duration time.Duration) error {
	locks := w.lockCount()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unlock(password, duration, Unlocked, StakePolicy{}, locks)
}

// lock clears both sessions. The caller must hold session.
func (w *Wallet) lock() {
	w.openSession.close()
	w.staking.close()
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

// check closes the expired sessions and returns the most capable one that is
// left. The caller must hold session.
func (w *Wallet) check() Mode {
	if w.closed {
		return Locked
	}
	if w.watch {
		return WatchOnly
	}
	if w.expired() {
		w.openSession.close()
		w.log().Debug("[wallet] Session expired")
	}
	if w.staking.expired() || w.staking.seed != nil && !time.Now().Before(w.policy.ExpiresAt) {
		w.staking.close()
		w.policy = StakePolicy{}
		w.log().Debug("[wallet] Staking session expired")
	}
	switch {
	case w.seed != nil:
		return Unlocked
	case w.staking.seed != nil:
		return StakingOnly
	}
	return Locked
}

// allows reports whether the session of a mode is open, even if there is also
// a more capable one. The caller must hold session.
func (w *Wallet) allows(mode Mode) bool {
	current := w.check()
	return current == mode || mode == StakingOnly && w.staking.seed != nil
}

// can is allows for callers that do not hold session.
func (w *Wallet) can(mode Mode) bool {
	w.session.Lock()
	defer w.session.Unlock()
	return w.allows(mode)
}

// Mode returns the current capability of the wallet. A full session hides a
// staking one.
func (w *Wallet) Mode() Mode { return w.current() }

// Staking reports whether a staking session is open, and when it ends.
func (w *Wallet) Staking() (until time.Time, open bool) {
	w.session.Lock()
	defer w.session.Unlock()
	if !w.allows(StakingOnly) {
		return time.Time{}, false
	}
	return w.staking.deadline, true
}

// Lock does not wait for other operations. They cannot start another
// signature, and an unlock in progress fails. It also ends a staking session.
func (w *Wallet) Lock() {
	w.session.Lock()
	defer w.session.Unlock()
	w.locks++
	w.lock()
}

// LockPayments ends the full session and keeps a staking one. It also cancels an
// unlock in progress.
func (w *Wallet) LockPayments() {
	w.session.Lock()
	defer w.session.Unlock()
	w.locks++
	w.openSession.close()
}

// LockStaking ends the staking session, forgets its policy and keeps the full
// one. It also cancels an unlock in progress.
func (w *Wallet) LockStaking() {
	w.session.Lock()
	defer w.session.Unlock()
	w.locks++
	w.staking.close()
	w.policy = StakePolicy{}
}

// Close locks the wallet, clears its keys and releases the file. It ends a scan
// in progress and waits for it, so the backend is no longer in use. It can be
// called again.
func (w *Wallet) Close() error {
	w.closing.Store(true)
	w.syncMu.Lock()
	defer w.syncMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	// Only the height can be missing. The next scan would find it again.
	if w.unsaved && w.save(w.s) != nil {
		w.log().Warn("[wallet] Last synchronized height not saved")
	}
	w.session.Lock()
	w.lock()
	w.closed = true
	w.session.Unlock()
	clear(w.key)
	w.s = state{}
	w.publish()
	return w.fileLock.Unlock()
}

// Info returns the public metadata.
func (w *Wallet) Info() Metadata { return w.view().Info }

// Addresses returns a copy of the stored addresses.
func (w *Wallet) Addresses() []Entry { return slices.Clone(w.view().Entries) }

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
	var seed []byte
	switch mode := w.check(); {
	case mode == Unlocked:
		seed = bytes.Clone(w.seed)
	case mode == StakingOnly && staking:
		seed = bytes.Clone(w.staking.seed)
	}
	w.session.Unlock()
	if seed == nil {
		return nil, ErrLocked
	}
	defer clear(seed)
	return derive(seed, w.view().Info.Network, index)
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
		return ErrAddress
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
