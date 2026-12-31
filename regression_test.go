// Overflows, replaced payments, sessions, durability and cancellation.

package wallet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	api "galben.org/node/walletapi"
)

var errTest = errors.New("simulated failure")

func units(bits uint) Amount { return must(api.FromUnits(new(big.Int).Lsh(big.NewInt(1), bits))) }
func maximum() Amount { return saturate(new(big.Int).Lsh(big.NewInt(1), 128)) }

func testKey(index uint64) *api.PrivateKey {
	return must(derive(must(master(testPhrase)), testNetwork, index))
}

func signed(sk *api.PrivateKey, ts, until uint64, fee string, rs ...api.Recipient) (ID, []byte) {
	tx := must(api.Payment(ts, until, sk.PublicKey(), rs, amount(fee)))
	ctx := api.Context{ChainID: testNetwork.ChainID}
	if err := ctx.Sign(tx, sk); err != nil {
		panic(err)
	}
	return must(ctx.Hash(tx)), must(api.Marshal(tx))
}

func to(address string, value Amount) api.Recipient {
	return api.Recipient{RecipientAddress: must(DecodeAddress(address)), Amount: value}
}

// pay signs a payment with an explicit timestamp, so tests need no pauses.
func pay(w *Wallet, source string, ts, until uint64, value, fee string) (Record, error) {
	r, err := w.payment(source, ts, until, []Payment{{must(EncodeAddress(Address{99})), amount(value)}}, amount(fee))
	if err != nil {
		return Record{}, err
	}
	rows, err := w.SignTransfer(Plan{w.s.Info.ID, must(w.tip()), []Record{r}})
	if err != nil {
		return Record{}, err
	}
	return rows[0], nil
}

func pool(t *testing.T) (*Wallet, *poolNode, string) {
	t.Helper()
	w, n, address := fixture(t)
	node := &poolNode{fakeNode: n}
	w.backend = node
	check(t, w.Unlock(testPassword, time.Hour))
	return w, node, address
}

func status(t *testing.T, w *Wallet, id ID) TransactionStatus {
	t.Helper()
	return w.s.Records[must(w.find(id))].Status
}

func size(w *Wallet) int64 { return must(os.Stat(w.path)).Size() }

// afterPublication replaces the result of the directory synchronization.
func afterPublication(t *testing.T, fn func() error) {
	previous := publishFile
	publishFile = func(path, prefix string, data []byte, replace bool) (bool, error) {
		published, err := previous(path, prefix, data, replace)
		if err == nil { err = fn() }
		return published, err
	}
	t.Cleanup(func() { publishFile = previous })
}

func TestSyncIgnoresOverflow(t *testing.T) {
	w, n, address := pool(t)
	other := must(EncodeAddress(Address{7}))
	_, transfer := signed(testKey(50), 100, 9, "0.0001", to(other, maximum()))
	_, batch := signed(testKey(51), 100, 9, "0.0001", to(other, maximum()), to(must(EncodeAddress(Address{8})), maximum()))
	_, incoming := signed(testKey(52), 100, 9, "0.0001", to(other, maximum()), to(address, amount("1")))
	n.raw = [][]byte{transfer, batch, incoming}
	check(t, w.Sync())
	if len(w.s.Records) != 0 {
		t.Fatal("unexpected records", w.s.Records)
	}
	id, valid := signed(testKey(53), 100, 9, "0.0001", to(address, amount("2")))
	n.raw = append(n.raw, valid)
	check(t, w.Sync())
	if len(w.s.Records) != 1 || status(t, w, id) != StatusPending {
		t.Fatal("valid payment lost", w.s.Records)
	}
	// Another device can use the same keys.
	inBatch, a := signed(testKey(54), 100, 9, "0.0001", to(other, amount("1")), to(address, amount("1")))
	sent, b := signed(testKey(0), 100, 9, "0.0001", to(other, amount("1")))
	sentBatch, c := signed(testKey(0), 101, 9, "0.0001", to(other, amount("1")), to(must(EncodeAddress(Address{8})), amount("1")))
	n.raw = append(n.raw, a, b, c)
	check(t, w.Sync())
	for _, id := range []ID{inBatch, sent, sentBatch} {
		if status(t, w, id) != StatusPending {
			t.Fatal("relevant payment lost")
		}
	}
	if must(w.Balance("")).PendingOutgoing != amount("3.0002") {
		t.Fatal("payment of another device not reserved")
	}
	n.failures["Pending"] = errTest
	if err := w.Sync(); !errors.Is(err, errTest) {
		t.Fatal("mempool failure hidden", err)
	}
}

func TestIncomingOverflow(t *testing.T) {
	w, n, address := pool(t)
	second := must(w.NewAddress(""))
	_, a := signed(testKey(50), 100, 9, "0.0001", to(address, units(127)))
	_, b := signed(testKey(51), 100, 9, "0.0001", to(address, units(127)))
	_, c := signed(testKey(52), 100, 9, "0.0001", to(second.Address, units(127)))
	for _, raw := range [][][]byte{{a, b}, {a, c}} {
		n.raw = raw
		check(t, w.Sync())
		x := must(w.Balance(""))
		if x.PendingIncoming != maximum() || x.Spendable != amount("10") || must(w.Balance(address)).Spendable != amount("10") {
			t.Fatal("wrong balance", x)
		}
	}
	n.raw = [][]byte{a, b}
	check(t, w.Sync())
	plan := must(w.PrepareTransfer(Request{Payments: []Payment{{must(EncodeAddress(Address{9})), amount("1")}}, Fee: amount("0.0001"), ValidUntilHeight: 5}))
	must(w.SignTransfer(plan))
	must(w.AuthorizeStake(StakeRequest{testNetwork, n.tip.Hash, testKey(3).PublicKey(), address, amount("1"), amount("0.0001")}))
}

func TestSupersededPayment(t *testing.T) {
	for _, tc := range []struct {
		name string
		until uint64
		reserved string
		want TransactionStatus
	}{
		{"same expiry", 20, "0", StatusReplaced},
		{"later expiry", 30, "0", StatusReplaced},
		// The node forgets the later payment first and accepts this one again.
		{"earlier expiry", 4, "6.00000001", StatusSigned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, n, address := pool(t)
			a := must(pay(w, address, 100, 20, "6", "0.00000001"))
			b := must(pay(w, address, 101, tc.until, "1", "0.00000001"))
			n.advance(1, 3)
			n.events = []Movement{{ID: b.ID, Height: 1, Block: n.tip.Hash, Raw: b.Raw}}
			check(t, w.Sync())
			if status(t, w, a.ID) != tc.want || must(w.Balance(address)).PendingOutgoing != amount(tc.reserved) {
				t.Fatal(status(t, w, a.ID), must(w.Balance(address)))
			}
			n.accounts[must(DecodeAddress(address))] = Account{Available: amount("9"), LastTransfer: b.Timestamp}
			if _, err := w.PrepareFeeChange(a.ID, amount("0.0001")); !errors.Is(err, ErrConflict) {
				t.Fatal("impossible fee change", err)
			}
			// A reorganization removes the later payment.
			n.accounts[must(DecodeAddress(address))] = Account{Available: amount("10")}
			n.events = nil
			n.advance(1, 4)
			check(t, w.Sync())
			if must(w.Balance(address)).PendingOutgoing != amount("7.00000002") {
				t.Fatal("reservation not restored", must(w.Balance(address)))
			}
		})
	}
}

func TestSupersededScope(t *testing.T) {
	w, n, first := pool(t)
	second := must(w.NewAddress("")).Address
	n.accounts[must(DecodeAddress(second))] = Account{Available: amount("10")}
	a := must(pay(w, first, 100, 20, "1", "0.00000001"))
	b := must(pay(w, first, 101, 20, "1", "0.00000001"))
	// A later payment remains valid after the earlier ones.
	newer := must(pay(w, first, 102, 10, "1", "0.00000001"))
	other := must(pay(w, second, 90, 20, "1", "0.00000001"))
	withdrawal := must(w.PrepareGenesisWithdrawal(ID{1}, Payment{first, amount("1")}, 20))
	n.advance(1, 3)
	n.events = []Movement{{ID: a.ID, Height: 1, Block: n.tip.Hash, Raw: a.Raw}, {ID: b.ID, Height: 1, Block: n.tip.Hash, Raw: b.Raw}}
	check(t, w.Sync())
	for id, want := range map[ID]TransactionStatus{a.ID: StatusConfirmed, b.ID: StatusConfirmed, newer.ID: StatusSigned, other.ID: StatusSigned, withdrawal.ID: StatusPrepared} {
		if got := status(t, w, id); got != want {
			t.Fatal(got, want)
		}
	}
}

func TestReplacementMissingFromBackup(t *testing.T) {
	w, n, address := pool(t)
	r := must(pay(w, address, 100, 20, "6", "0.00000001"))
	check(t, w.Backup(w.path+".bak"))
	change := must(w.SignTransfer(must(w.PrepareFeeChange(r.ID, amount("0.00000002")))))[0]
	old := must(Open(w.path+".bak", testPassword, Config{Network: testNetwork, Backend: n}))
	defer old.Close()
	n.advance(1, 3)
	n.events = []Movement{{ID: change.ID, Height: 1, Block: n.tip.Hash, Raw: change.Raw}}
	check(t, old.Sync())
	if status(t, old, r.ID) != StatusReplaced || must(old.Balance("")).PendingOutgoing != (Amount{}) {
		t.Fatal("replaced payment still reserved")
	}
}

func TestReplacedVersionAfterExpiry(t *testing.T) {
	w, n, address := pool(t)
	r := must(pay(w, address, 100, 20, "6", "0.00000001"))
	change := must(w.SignTransfer(must(w.PrepareFeeChange(r.ID, amount("0.00000002")))))[0]
	n.advance(1, 3)
	n.events = []Movement{{ID: change.ID, Height: 1, Block: n.tip.Hash, Raw: change.Raw}}
	for _, height := range []uint64{1, 20} {
		n.tip.Height = height
		check(t, w.Sync())
		if status(t, w, r.ID) != StatusReplaced || status(t, w, change.ID) != StatusConfirmed {
			t.Fatal(height, status(t, w, r.ID))
		}
	}
}

func TestSignerSession(t *testing.T) {
	w, _, address := pool(t)
	w.s.Entries[0].Index = 5
	if _, err := w.signer(address); !errors.Is(err, ErrAuth) {
		t.Fatal("wrong key accepted", err)
	}
	policy := StakePolicy{true, []PublicKey{testKey(3).PublicKey()}, address, amount("8"), amount("0.00001"), amount("3"), time.Now().Add(time.Minute)}
	w.Lock()
	check(t, w.UnlockStaking(testPassword, policy))
	if _, err := w.derive(0, false); !errors.Is(err, ErrLocked) {
		t.Fatal("full session assumed", err)
	}
	must(w.derive(0, true))
	w.Lock()
	if _, err := w.derive(0, true); !errors.Is(err, ErrLocked) {
		t.Fatal("key derived after Lock", err)
	}
}

func TestForeignRecordsAreTemporary(t *testing.T) {
	w, n, address := pool(t)
	check(t, w.Sync())
	empty := size(w)
	for i := uint64(0); i < 30; i++ {
		_, raw := signed(testKey(50), 100+i, 9, "0.0001", to(address, amount("1")))
		n.raw = [][]byte{raw}
		check(t, w.Sync())
		if len(w.s.Records) != 1 || len(w.s.Records[0].Raw) != 0 {
			t.Fatal("foreign records accumulated", len(w.s.Records))
		}
	}
	n.raw = nil
	check(t, w.Sync())
	if len(w.s.Records) != 0 || size(w) > empty+16 {
		t.Fatal("file did not shrink", empty, size(w))
	}
	id, raw := signed(testKey(50), 200, 9, "0.0001", to(address, amount("1")))
	n.advance(1, 3)
	n.events = []Movement{{ID: id, Height: 1, Block: n.tip.Hash, Raw: raw}}
	check(t, w.Sync())
	if status(t, w, id) != StatusConfirmed || size(w)-empty > 2<<10 {
		t.Fatal("large confirmed record", size(w)-empty)
	}
	// A pruned node no longer returns the movement.
	n.events = nil
	n.advance(2, 4)
	check(t, w.Sync())
	if status(t, w, id) != StatusConfirmed {
		t.Fatal("pruned record lost")
	}
}

func TestLocalPaymentAfterReorganization(t *testing.T) {
	w, n, address := pool(t)
	r := must(pay(w, address, 100, 20, "1", "0.00000001"))
	n.advance(1, 3)
	n.events = []Movement{{ID: r.ID, Height: 1, Block: n.tip.Hash, Raw: r.Raw}}
	check(t, w.Sync())
	n.events = nil
	n.advance(1, 4)
	check(t, w.Sync())
	if status(t, w, r.ID) != StatusOrphaned {
		t.Fatal(status(t, w, r.ID))
	}
	check(t, w.BroadcastTransfer(r.ID))
	if len(n.frames) != 1 || !bytes.Equal(n.frames[0], r.Raw) {
		t.Fatal("signed bytes lost")
	}
}

// Files from earlier versions keep foreign bytes and unconfirmed records.
func TestCompactsEarlierFile(t *testing.T) {
	w, n, address := pool(t)
	local := must(pay(w, address, 100, 20, "1", "0.00000001"))
	n.advance(1, 3)
	s := w.s
	for i := uint64(0); i < 3; i++ {
		id, raw := signed(testKey(50), 100+i, 9, "0.0001", to(address, amount("1")))
		r := must(describe(s, id, raw))
		r.Raw, r.Status = raw, []TransactionStatus{StatusOrphaned, StatusExpired, StatusConfirmed}[i]
		if r.Status == StatusConfirmed { r.Height, r.Block = 1, n.tip.Hash }
		s.Records = append(s.Records, r)
	}
	check(t, w.save(s))
	before := size(w)
	check(t, w.Close())
	w = must(Open(w.path, testPassword, Config{Network: testNetwork, Backend: n}))
	defer w.Close()
	check(t, w.Sync())
	if len(w.s.Records) != 2 || !bytes.Equal(w.s.Records[0].Raw, local.Raw) || w.s.Records[1].Status != StatusConfirmed || w.s.Records[1].Raw != nil {
		t.Fatal("wrong records", len(w.s.Records))
	}
	if size(w) > before/2 {
		t.Fatal("not compacted", before, size(w))
	}
}

func TestFileLimits(t *testing.T) {
	w, n, address := pool(t)
	s := w.s
	s.Entries = slices.Clone(s.Entries)
	s.Entries[0].Label = strings.Repeat("x", 86<<20)
	check(t, w.save(s))
	n.advance(1, 3)
	if err := w.Sync(); !errors.Is(err, ErrFileSize) {
		t.Fatal("history used the reserved space", err)
	}
	must(pay(w, address, 100, 20, "1", "0.00000001"))
	must(w.NewAddress(""))
	if err := w.SetAddress(0, strings.Repeat("x", 97<<20), false); !errors.Is(err, ErrFileSize) {
		t.Fatal(err)
	}
	if len(w.s.Entries[0].Label) != 86<<20 {
		t.Fatal("failed change published")
	}
}

func TestSyncWritesOnlyChanges(t *testing.T) {
	w, n, address := pool(t)
	_, raw := signed(testKey(50), 100, 9, "0.0001", to(address, amount("1")))
	n.raw = [][]byte{raw}
	check(t, w.Sync())
	before := must(os.Stat(w.path))
	check(t, w.Sync())
	if !os.SameFile(before, must(os.Stat(w.path))) {
		t.Fatal("unchanged file replaced")
	}
	n.advance(1, 3)
	check(t, w.Sync())
	if os.SameFile(before, must(os.Stat(w.path))) {
		t.Fatal("height not saved")
	}
	check(t, w.Close())
	w = must(Open(w.path, testPassword, Config{Network: testNetwork, Backend: n}))
	defer w.Close()
	if height, rows := w.CachedHistory(0, 10); height != 1 || len(rows) != 1 {
		t.Fatal("cache lost", height, rows)
	}
}

func TestInternalAfterDiscovery(t *testing.T) {
	w, n, first := pool(t)
	second := must(entry(must(master(testPhrase)), testNetwork, 1)).Address
	own, a := signed(testKey(0), 100, 20, "0.0001", to(second, amount("1")))
	mixed, b := signed(testKey(0), 101, 20, "0.0001", to(second, amount("1")), to(must(EncodeAddress(Address{9})), amount("1")))
	n.advance(1, 3)
	n.events = []Movement{{ID: own, Height: 1, Block: n.tip.Hash, Raw: a}, {ID: mixed, Height: 1, Block: n.tip.Hash, Raw: b}}
	check(t, w.Sync())
	if len(w.s.Records) != 2 || w.s.Records[0].Internal {
		t.Fatal("unknown address classified as internal", first)
	}
	check(t, w.Discover(0, 3))
	n.events = nil
	check(t, w.Sync())
	if len(w.s.Entries) != 2 || !w.s.Records[must(w.find(own))].Internal || w.s.Records[must(w.find(mixed))].Internal {
		t.Fatal("stale classification")
	}
}

// block pauses the first call to method until release is closed.
func block(n *fakeNode, method string) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	n.before = func(m string) {
		if m == method {
			once.Do(func() { close(entered); <-release })
		}
	}
	return entered, release
}

func (w *Wallet) testSeed() []byte {
	w.session.Lock()
	defer w.session.Unlock()
	return bytes.Clone(w.seed)
}

func TestLockDuringSync(t *testing.T) {
	w, n, _ := pool(t)
	entered, release := block(n.fakeNode, "Movements")
	done := make(chan error, 1)
	go func() { done <- w.Sync() }()
	<-entered
	locked := make(chan struct{})
	go func() { w.Lock(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(5*time.Second):
		t.Error("Lock waited for the backend")
	}
	if w.Mode() != Locked || w.testSeed() != nil {
		t.Error("seed still available")
	}
	close(release)
	check(t, <-done)
}

func TestExpiryDuringSync(t *testing.T) {
	w, n, _ := pool(t)
	check(t, w.Unlock(testPassword, 50*time.Millisecond))
	entered, release := block(n.fakeNode, "Movements")
	done := make(chan error, 1)
	go func() { done <- w.Sync() }()
	<-entered
	for deadline := time.Now().Add(5*time.Second); w.testSeed() != nil && time.Now().Before(deadline); {
		time.Sleep(5*time.Millisecond)
	}
	if w.testSeed() != nil {
		t.Error("expired seed still in memory")
	}
	close(release)
	check(t, <-done)
}

func TestLockDuringOperations(t *testing.T) {
	w, n, address := pool(t)
	plan := must(w.PrepareTransfer(Request{Payments: []Payment{{must(EncodeAddress(Address{9})), amount("1")}}, Fee: amount("0.0001"), ValidUntilHeight: 5}))
	calls := 0
	// Lock at the last tip check, when the signature already exists.
	n.before = func(m string) {
		if m == "Tip" {
			if calls++; calls == 2 { w.Lock() }
		}
	}
	if rows, err := w.SignTransfer(plan); !errors.Is(err, ErrLocked) || rows != nil || len(w.s.Records) != 0 {
		t.Fatal("signature delivered after Lock", err)
	}
	n.before = nil
	check(t, w.Unlock(testPassword, time.Hour))
	calls = 0
	n.before = func(m string) {
		if m == "Tip" {
			if calls++; calls == 2 { w.Lock() }
		}
	}
	if raw, err := w.AuthorizeStake(StakeRequest{testNetwork, n.tip.Hash, testKey(3).PublicKey(), address, amount("1"), amount("0.0001")}); !errors.Is(err, ErrLocked) || raw != nil || len(w.s.Grants) != 0 {
		t.Fatal("stake delivered after Lock", err)
	}
	n.before = nil
	// An unlock that waits for another operation loses against Lock.
	entered, release := block(n.fakeNode, "Movements")
	done, unlocked := make(chan error, 1), make(chan error, 1)
	go func() { done <- w.Sync() }()
	<-entered
	locks := w.lockCount()
	go func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		unlocked <- w.unlock(testPassword, time.Hour, Unlocked, StakePolicy{}, locks)
	}()
	w.Lock()
	close(release)
	check(t, <-done)
	if err := <-unlocked; !errors.Is(err, ErrLocked) || w.Mode() != Locked {
		t.Fatal("unlocked after Lock", err)
	}
}

func TestSessionStress(t *testing.T) {
	w, n, address := pool(t)
	var wg sync.WaitGroup
	for _, fn := range []func(){
		func() { _ = w.Unlock(testPassword, time.Minute) },
		func() { w.Lock(); w.Mode() },
		func() { _ = w.Sync(); _, _ = w.Balance("") },
		func() { _, _ = w.NewAddress(""); _ = w.Discover(0, 1) },
		func() {
			_, _ = w.AuthorizeStake(StakeRequest{testNetwork, n.tip.Hash, testKey(3).PublicKey(), address, amount("1"), amount("0.0001")})
		},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 { fn() }
		}()
	}
	wg.Wait()
	check(t, w.Close())
	if w.Mode() != Locked || !errors.Is(w.Unlock(testPassword, 0), ErrLocked) {
		t.Fatal("closed wallet unlocked")
	}
}

func TestSessionClocks(t *testing.T) {
	w, _, _ := pool(t)
	// The computer slept: only the wall clock advanced.
	w.wall = time.Now().Round(0).Add(-time.Second)
	if w.Mode() != Locked {
		t.Fatal("session survived sleep")
	}
	check(t, w.Unlock(testPassword, time.Hour))
	// The wall clock moved back: only the monotonic clock expired.
	w.wall, w.deadline = w.wall.Add(24*time.Hour), time.Now().Add(-time.Second)
	if w.Mode() != Locked {
		t.Fatal("session extended by the wall clock")
	}
}

func TestStakeGrants(t *testing.T) {
	w, n, address := pool(t)
	authorize := func(value string) error {
		_, err := w.AuthorizeStake(StakeRequest{testNetwork, n.tip.Hash, testKey(3).PublicKey(), address, amount(value), amount("0.0001")})
		return err
	}
	n.advance(10, 1)
	check(t, authorize("1"))
	n.advance(11, 2)
	check(t, authorize("1"))
	n.advance(10+grantDepth, 3)
	check(t, authorize("1"))
	if len(w.s.Grants) != 3 {
		t.Fatal("recent grant pruned", len(w.s.Grants))
	}
	n.advance(11+grantDepth, 4)
	check(t, authorize("1"))
	if len(w.s.Grants) != 3 || w.s.Grants[0].Height != 11 {
		t.Fatal("old grant kept", w.s.Grants)
	}
	n.advance(11, 2)
	if err := authorize("2"); !errors.Is(err, ErrConflict) {
		t.Fatal("conflicting grant", err)
	}
	check(t, authorize("1"))
	// Earlier files have no heights. They count from the next grant.
	w.s.Grants = []grant{{Parent: [64]byte{9}, Source: address}}
	n.advance(5000, 5)
	check(t, authorize("1"))
	if len(w.s.Grants) != 2 || w.s.Grants[0].Height != 5000 {
		t.Fatal("grant without height", w.s.Grants)
	}
	var old grant
	check(t, json.Unmarshal([]byte(`{"Source":"x"}`), &old))
	if old.Source != "x" || old.Height != 0 {
		t.Fatal(old)
	}
}

func TestUncertainDurability(t *testing.T) {
	w, n, address := pool(t)
	cfg := Config{Network: testNetwork, Backend: n}
	failing := true
	afterPublication(t, func() error {
		if failing { return errTest }
		return nil
	})
	reopened := func(password []byte) state {
		t.Helper()
		copied := filepath.Join(t.TempDir(), "copy")
		check(t, os.WriteFile(copied, must(os.ReadFile(w.path)), 0600))
		x := must(Open(copied, password, cfg))
		defer x.Close()
		return x.s
	}
	if _, err := w.NewAddress(""); !errors.Is(err, ErrUncertain) || !errors.Is(err, errTest) {
		t.Fatal(err)
	}
	if len(w.s.Entries) != 2 || len(reopened(testPassword).Entries) != 2 {
		t.Fatal("memory and file differ")
	}
	if r, err := pay(w, address, 100, 20, "1", "0.0001"); !errors.Is(err, ErrUncertain) || r.Raw != nil {
		t.Fatal("signature delivered", err)
	}
	if len(w.s.Records) != 1 || len(reopened(testPassword).Records) != 1 {
		t.Fatal("reservation lost")
	}
	id := w.s.Records[0].ID
	if err := w.BroadcastTransfer(id); !errors.Is(err, ErrUncertain) || len(n.frames) != 0 {
		t.Fatal("payment sent without a durable reservation", err)
	}
	req := StakeRequest{testNetwork, n.tip.Hash, testKey(3).PublicKey(), address, amount("1"), amount("0.0001")}
	for range 2 {
		if raw, err := w.AuthorizeStake(req); !errors.Is(err, ErrUncertain) || raw != nil {
			t.Fatal("stake delivered", err)
		}
	}
	next := []byte("next-password")
	if err := w.ChangePassword(testPassword, next); !errors.Is(err, ErrUncertain) || w.Mode() != Locked {
		t.Fatal(err)
	}
	if len(reopened(next).Records) != 1 {
		t.Fatal("new password unusable")
	}
	// An unchanged Sync still confirms the file.
	if err := w.Sync(); !errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	failing = false
	check(t, w.Sync())
	if w.unsynced {
		t.Fatal("file not confirmed")
	}
	check(t, w.Unlock(next, time.Hour))
	check(t, w.BroadcastTransfer(id))
	must(w.AuthorizeStake(req))

	failing = true
	path := filepath.Join(t.TempDir(), "new")
	created, phrase, err := Create(path, testPassword, cfg)
	if created != nil || !errors.Is(err, ErrUncertain) || len(strings.Fields(phrase)) != 24 {
		t.Fatal("phrase of an existing file lost", err)
	}
	x := must(Open(path, testPassword, cfg))
	defer x.Close()
	if x.Addresses()[0] != must(entry(must(master(phrase)), testNetwork, 0)) {
		t.Fatal("phrase does not match the file")
	}
}

func TestFailedWriteKeepsState(t *testing.T) {
	w, n, address := pool(t)
	path := w.path
	// The directory of the temporary file does not exist.
	w.path = filepath.Join(filepath.Dir(path), "missing", "file")
	before := w.s
	if _, err := pay(w, address, 100, 20, "1", "0.0001"); err == nil || errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	if err := w.ChangePassword(testPassword, []byte("next")); err == nil || errors.Is(err, ErrUncertain) {
		t.Fatal(err)
	}
	if len(w.s.Records) != len(before.Records) || w.unsynced || w.Mode() != Unlocked {
		t.Fatal("failed write published")
	}
	w.path = path
	check(t, w.Close())
	x := must(Open(path, testPassword, Config{Network: testNetwork, Backend: n}))
	check(t, x.Close())
}

func TestRemovesOwnTemporaryFiles(t *testing.T) {
	w, n, _ := pool(t)
	path := w.path
	check(t, w.Close())
	own, other := tempPrefix(path)+"123", tempPrefix(path+"2")+"123"
	for _, name := range []string{own, other} {
		check(t, os.WriteFile(filepath.Join(filepath.Dir(path), name), []byte{1}, 0600))
	}
	x := must(Open(path, testPassword, Config{Network: testNetwork, Backend: n}))
	defer x.Close()
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), own)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temporary file kept", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), other)); err != nil {
		t.Fatal("file of another wallet removed", err)
	}
}

func TestFeeChangeLimits(t *testing.T) {
	w, _, address := pool(t)
	r := must(pay(w, address, 100, 20, "1", "0.00001"))
	for fee, want := range map[string]error{"0.000005": ErrInvalid, "0.00001": ErrInvalid, "0.00001099": ErrInvalid, "0.000011": nil, "0.0001": nil} {
		if _, err := w.PrepareFeeChange(r.ID, amount(fee)); !errors.Is(err, want) {
			t.Fatal(fee, err)
		}
	}
	high := must(w.SignTransfer(must(w.PrepareFeeChange(r.ID, amount("0.000095")))))[0]
	// Every signed version counts, not only the one that was requested.
	if _, err := w.PrepareFeeChange(r.ID, amount("0.00002")); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := w.PrepareFeeChange(high.ID, amount("0.000099")); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	must(w.PrepareFeeChange(high.ID, amount("0.0001")))
}

func TestCancellation(t *testing.T) {
	w, n, _ := pool(t)
	run := func(method string, after int, fn func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		n.before = func(m string) {
			if m == method {
				if calls++; calls == after { cancel() }
			}
		}
		if err := fn(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(method, after, err)
		}
		n.before = nil
	}
	balance := func(ctx context.Context) error { _, err := w.BalanceContext(ctx, ""); return err }
	discover := func(ctx context.Context) error { return w.DiscoverContext(ctx, 5, 3) }
	n.advance(1, 3)
	run("Tip", 1, w.SyncContext)
	run("Tip", 2, w.SyncContext)
	if w.s.Height != 0 {
		t.Fatal("cancelled Sync published")
	}
	run("Account", 1, balance)
	run("Tip", 2, balance)
	run("Account", 2, discover)
	run("Tip", 2, discover)
	if len(w.s.Entries) != 1 {
		t.Fatal("cancelled discovery published")
	}
	// Cancellation also applies while another operation holds the wallet.
	w.mu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := discover(ctx)
	w.mu.Unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	// A changed tip keeps its own error.
	calls := 0
	n.before = func(m string) {
		if m == "Tip" {
			if calls++; calls == 2 { n.advance(2, 4) }
		}
	}
	if err := balance(context.Background()); !errors.Is(err, ErrBackend) {
		t.Fatal(err)
	}
}

func TestDiscoverStopsAtFirstMovement(t *testing.T) {
	w, n, address := pool(t)
	second := must(entry(must(master(testPhrase)), testNetwork, 1)).Address
	id, raw := signed(testKey(50), 100, 20, "0.0001", to(second, amount("1")))
	n.events = []Movement{{ID: id, Height: 1, Block: [64]byte{1}, Raw: raw}, {ID: id, Height: 1, Block: [64]byte{1}, Raw: raw}}
	visits := 0
	w.backend = countingNode{n, &visits}
	check(t, w.Discover(0, 3))
	if len(w.s.Entries) != 2 || w.s.Entries[0].Address != address || w.s.Entries[1].Address != second || visits != 1 {
		t.Fatal("wrong discovery", w.s.Entries, visits)
	}
}

type countingNode struct {
	*poolNode
	visits *int
}

func (n countingNode) Movements(a Address, visit func(Movement) error) error {
	return n.poolNode.Movements(a, func(m Movement) error { *n.visits++; return visit(m) })
}

func TestSubmitErrors(t *testing.T) {
	w, n, address := pool(t)
	r := must(pay(w, address, 100, 20, "1", "0.0001"))
	n.failures["Submit"] = errTest
	if err := w.BroadcastTransfer(r.ID); !errors.Is(err, errTest) || status(t, w, r.ID) != StatusSigned {
		t.Fatal("temporary failure changed the status", err)
	}
	n.failures["Submit"] = errors.Join(ErrRejected, errTest)
	if err := w.BroadcastTransfer(r.ID); !errors.Is(err, ErrRejected) || status(t, w, r.ID) != StatusRejected {
		t.Fatal("rejection not stored", err)
	}
	if must(w.Balance("")).PendingOutgoing != amount("1.0001") {
		t.Fatal("rejection released the reservation")
	}
}

func TestSignChecks(t *testing.T) {
	w, n, address := pool(t)
	request := Request{Payments: []Payment{{must(EncodeAddress(Address{9})), amount("6")}}, Fee: amount("0.0001"), ValidUntilHeight: 5}
	plan := must(w.PrepareTransfer(request))
	tip := n.tip
	n.advance(1, 3)
	if _, err := w.SignTransfer(plan); !errors.Is(err, ErrBackend) {
		t.Fatal("changed tip accepted", err)
	}
	n.tip = tip
	a := must(DecodeAddress(address))
	n.accounts[a] = Account{Available: amount("5")}
	if _, err := w.SignTransfer(plan); !errors.Is(err, ErrFunds) {
		t.Fatal("missing funds accepted", err)
	}
	n.accounts[a] = Account{Available: amount("10"), LastTransfer: plan.parts[0].Timestamp}
	if _, err := w.SignTransfer(plan); !errors.Is(err, ErrTimestamp) {
		t.Fatal("confirmed timestamp reused", err)
	}
	n.accounts[a] = Account{Available: amount("10")}
	must(pay(w, address, 100, 20, "1", "0.0001"))
	if _, err := pay(w, address, 100, 20, "2", "0.0001"); !errors.Is(err, ErrTimestamp) {
		t.Fatal("local timestamp reused", err)
	}
	if len(w.s.Records) != 1 {
		t.Fatal("failed signature stored")
	}
}

func TestStakeChecks(t *testing.T) {
	w, n, address := pool(t)
	producer := testKey(3).PublicKey()
	policy := StakePolicy{true, []PublicKey{producer}, address, amount("8"), amount("0.00001"), amount("3"), time.Now().Add(time.Minute)}
	check(t, w.UnlockStaking(testPassword, policy))
	valid := StakeRequest{testNetwork, n.tip.Hash, producer, address, amount("1"), amount("0.00001")}
	for name, tc := range map[string]struct {
		change func(*StakeRequest)
		want error
	}{
		"fee": {func(r *StakeRequest) { r.Fee = amount("0.00001001") }, ErrPolicy},
		"stake": {func(r *StakeRequest) { r.Amount = amount("8.1") }, ErrPolicy},
		"remaining balance": {func(r *StakeRequest) { r.Amount = amount("7") }, ErrFunds},
		"parent": {func(r *StakeRequest) { r.Parent[0] ^= 1 }, ErrPolicy},
		"network": {func(r *StakeRequest) { r.Network.ChainID[0] ^= 1 }, ErrPolicy},
	} {
		r := valid
		tc.change(&r)
		if _, err := w.AuthorizeAutomaticStake(r); !errors.Is(err, tc.want) {
			t.Fatal(name, err)
		}
	}
	must(w.AuthorizeAutomaticStake(valid))
}

// The node releases a deposit in the next block, so the same funds can finance
// the next deposit or payment. The displayed amounts do not change.
func TestNextBlockFunds(t *testing.T) {
	w, n, address := pool(t)
	producer := testKey(3).PublicKey()
	a := must(DecodeAddress(address))
	dst := must(EncodeAddress(Address{5}))
	fee := amount("0.00001")
	n.accounts[a] = Account{Available: amount("5.5"), NextBlock: amount("5.5")}
	for height := uint64(1); height <= 3; height++ {
		must(w.AuthorizeStake(StakeRequest{testNetwork, n.tip.Hash, producer, address, amount("5"), fee}))
		n.advance(height, byte(height))
		n.accounts[a] = Account{Available: amount("0.49"), Locked: amount("5"), NextBlock: amount("5.49")}
	}
	b := must(w.Balance(address))
	if b.Available != amount("0.49") || b.Locked != amount("5") || b.Spendable != amount("0.49") || b.Total != amount("5.49") {
		t.Fatal("displayed balance changed", b)
	}
	request := StakeRequest{testNetwork, n.tip.Hash, producer, address, amount("5.49"), fee}
	if _, err := w.AuthorizeStake(request); !errors.Is(err, ErrFunds) {
		t.Fatal("deposit above the funds of the next block", err)
	}
	transfer := func(value string) (Plan, error) {
		return w.PrepareTransfer(Request{Payments: []Payment{{dst, amount(value)}}, Fee: fee, ValidUntilHeight: 9})
	}
	if _, err := transfer("5.49"); !errors.Is(err, ErrFunds) {
		t.Fatal("payment above the funds of the next block", err)
	}
	must(w.SignTransfer(must(transfer("2"))))
	if must(w.Balance(address)).Spendable != (Amount{}) {
		t.Fatal("reservation not subtracted from the displayed balance")
	}
	// The reserved payment leaves 3.48999.
	request.Amount = amount("3.49")
	if _, err := w.AuthorizeStake(request); !errors.Is(err, ErrFunds) {
		t.Fatal("deposit uses reserved funds", err)
	}
	policy := StakePolicy{true, []PublicKey{producer}, address, amount("8"), fee, amount("1"), time.Now().Add(time.Minute)}
	check(t, w.UnlockStaking(testPassword, policy))
	request.Amount = amount("2.49")
	if _, err := w.AuthorizeAutomaticStake(request); !errors.Is(err, ErrFunds) {
		t.Fatal("minimum balance ignored", err)
	}
	request.Amount = amount("2.48")
	must(w.AuthorizeAutomaticStake(request))
	// The funds are gone if a reorganization removes the released deposit.
	n.advance(4, 4)
	n.accounts[a] = Account{Available: amount("0.49"), NextBlock: amount("0.49")}
	request.Parent = n.tip.Hash
	if _, err := w.AuthorizeAutomaticStake(request); !errors.Is(err, ErrFunds) {
		t.Fatal("deposit without funds", err)
	}
}

func TestOpenAnotherNetwork(t *testing.T) {
	w, n, _ := pool(t)
	check(t, w.Close())
	other := testNetwork
	other.ChainID[0]++
	if _, err := Open(w.path, testPassword, Config{Network: other, Backend: n}); !errors.Is(err, ErrNetwork) {
		t.Fatal(err)
	}
}

func BenchmarkSyncForeignPool(b *testing.B) {
	n := &poolNode{fakeNode: newNode()}
	w := must(Restore(filepath.Join(b.TempDir(), "wallet"), testPassword, Config{Network: testNetwork, Backend: n}, testPhrase))
	defer w.Close()
	other := must(EncodeAddress(Address{7}))
	for i := uint64(0); i < 10000; i++ {
		_, raw := signed(testKey(50), 100+i, 9, "0.0001", to(other, amount("1")))
		n.raw = append(n.raw, raw)
	}
	for b.Loop() {
		if err := w.Sync(); err != nil {
			b.Fatal(err)
		}
	}
}
