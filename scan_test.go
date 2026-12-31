// Queries during a scan, snapshots, incremental scans and saved heights.

package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	api "galben.org/node/walletapi"
)

// finish fails if fn does not return promptly.
func finish(t *testing.T, name string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal(name, "waited for the scan")
	}
}

// blockScan pauses every call to Movements until release is closed.
func blockScan(n *fakeNode) (entered, release chan struct{}) {
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	n.before = func(m string) {
		if m == "Movements" {
			once.Do(func() { close(entered) })
			<-release
		}
	}
	return entered, release
}

func TestOperationsDuringScan(t *testing.T) {
	w, n, address := pool(t)
	id, raw := signed(testKey(50), 100, 9, "0.0001", to(address, amount("1")))
	n.raw = [][]byte{raw}
	check(t, w.Sync())
	n.advance(1, 3)
	n.events = []Movement{{ID: id, Height: 1, Block: n.tip.Hash, Raw: raw}}
	entered, release := blockScan(n.fakeNode)
	done := make(chan error, 1)
	go func() { done <- w.Sync() }()
	<-entered

	var second Entry
	var payment Record
	finish(t, "Balance", func() {
		if b := must(w.Balance("")); b.Available != amount("10") || b.PendingIncoming != amount("1") {
			t.Error("wrong balance", b)
		}
	})
	finish(t, "Addresses", func() {
		if len(w.Addresses()) != 1 || w.Info().NextAddressIndex != 1 {
			t.Error("wrong addresses")
		}
	})
	finish(t, "History", func() {
		if len(w.History(0, 10)) != 1 || len(w.PendingHistory(0, 10)) != 1 {
			t.Error("wrong history")
		}
	})
	finish(t, "NewAddress", func() { second = must(w.NewAddress("during")) })
	finish(t, "PrepareTransfer", func() {
		plan := must(w.PrepareTransfer(Request{Payments: []Payment{{must(EncodeAddress(Address{9})), amount("2")}}, Fee: amount("0.0001"), ValidUntilHeight: 5}))
		payment = must(w.SignTransfer(plan))[0]
	})
	finish(t, "Broadcast", func() { check(t, w.BroadcastTransfer(payment.ID)) })
	finish(t, "HistoryStatus", func() {
		if h := w.HistoryStatus(); h.Current || h.Height != 0 {
			t.Error("stale history reported as current", h)
		}
	})
	finish(t, "Lock", w.Lock)
	if w.Mode() != Locked {
		t.Error("not locked")
	}
	// A second scan waits for its turn, but it can be cancelled.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := w.SyncContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("two scans at a time", err)
	}
	close(release)
	check(t, <-done)
	if entries := w.Addresses(); len(entries) != 2 || entries[1] != second {
		t.Fatal("address lost", entries)
	}
	if status(t, w, payment.ID) != StatusPending || status(t, w, id) != StatusConfirmed || !w.HistoryStatus().Current {
		t.Fatal("wrong state after the scan", status(t, w, payment.ID), status(t, w, id))
	}
	path := w.path
	check(t, w.Close())
	x := must(Open(path, testPassword, Config{Network: testNetwork, Backend: n}))
	defer x.Close()
	if len(x.Addresses()) != 2 || status(t, x, payment.ID) != StatusPending {
		t.Fatal("changes not saved")
	}
}

func TestCloseDuringScan(t *testing.T) {
	w, n, _ := pool(t)
	id, raw := signed(testKey(50), 100, 9, "0.0001", to(w.Addresses()[0].Address, amount("1")))
	n.advance(1, 3)
	n.events = []Movement{{ID: id, Height: 1, Block: n.tip.Hash, Raw: raw}}
	entered, release := blockScan(n.fakeNode)
	done, closed := make(chan error, 1), make(chan error, 1)
	go func() { done <- w.Sync() }()
	<-entered
	go func() { closed <- w.Close() }()
	for !w.closing.Load() {
		time.Sleep(time.Millisecond)
	}
	select {
	case <-closed:
		t.Fatal("closed while the backend was in use")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrBackend) {
		t.Fatal("scan not interrupted", err)
	}
	check(t, <-closed)
	if len(w.Addresses()) != 0 || w.Info() != (Metadata{}) {
		t.Fatal("closed wallet still published")
	}
	if _, err := w.Balance(""); !errors.Is(err, ErrBackend) {
		t.Fatal(err)
	}
}

// chainNode is a node with snapshots and range queries.
type chainNode struct {
	*poolNode
	pinned   bool
	earliest uint64
	ranges   int
}

func (n *chainNode) Snapshot() (api.Backend, error) {
	copied := *n.fakeNode
	copied.before = nil
	return &chainNode{poolNode: &poolNode{&copied, n.raw}, pinned: true, earliest: n.earliest}, n.call("Snapshot")
}
func (n *chainNode) EarliestHeight() (uint64, error) { return n.earliest, nil }

func TestBalanceSnapshot(t *testing.T) {
	w, n, address := pool(t)
	node := &chainNode{poolNode: n}
	w.backend = node
	a := must(DecodeAddress(address))
	// The chain moves just after the snapshot.
	n.before = func(m string) {
		if m == "Snapshot" {
			n.advance(n.tip.Height+1, byte(n.tip.Height+10))
			n.accounts = map[Address]Account{a: {Available: amount("10"), Locked: amount("2"), Immature: amount("1")}}
		}
	}
	for height := range uint64(3) {
		b, tip, err := w.BalanceAt(t.Context(), "")
		check(t, err)
		if tip.Height != height || height > 0 && b.Total != amount("13") {
			t.Fatal("balance of another tip", tip.Height, b)
		}
	}
	if w.HistoryStatus().Current {
		t.Fatal("the history was never synchronized")
	}
}

func TestInternalNotIncoming(t *testing.T) {
	w, n, first := pool(t)
	second := must(w.NewAddress("")).Address
	outside := must(EncodeAddress(Address{9}))
	_, internal := signed(testKey(0), 100, 20, "0.0001", to(second, amount("1")))
	_, mixed := signed(testKey(0), 101, 20, "0.0001", to(second, amount("2")), to(outside, amount("3")))
	_, received := signed(testKey(50), 100, 20, "0.0001", to(second, amount("4")))
	n.raw = [][]byte{internal, mixed, received}
	check(t, w.Sync())
	total, one, two := must(w.Balance("")), must(w.Balance(first)), must(w.Balance(second))
	if total.PendingIncoming != amount("4") || total.PendingOutgoing != amount("6.0002") || total.Spendable != amount("3.9998") {
		t.Fatal("wrong total", total)
	}
	// Each address still shows its own payments.
	if two.PendingIncoming != amount("7") || one.PendingIncoming != (Amount{}) || one.PendingOutgoing != amount("6.0002") {
		t.Fatal("wrong address balance", one, two)
	}
}

func TestHeightWrites(t *testing.T) {
	w, n, address := pool(t)
	check(t, w.Sync())
	file := func() os.FileInfo { return must(os.Stat(w.path)) }
	n.advance(1, 1)
	check(t, w.Sync())
	before := file()
	for height := uint64(2); height < 20; height++ {
		n.advance(height, byte(height))
		check(t, w.Sync())
		if got, _ := w.CachedHistory(0, 1); got != height || !w.HistoryStatus().Current {
			t.Fatal("height not published", got)
		}
	}
	if !os.SameFile(before, file()) {
		t.Fatal("height written after every block")
	}
	w.heightSaved = w.heightSaved.Add(-heightInterval)
	n.advance(20, 20)
	check(t, w.Sync())
	if os.SameFile(before, file()) || w.unsaved {
		t.Fatal("height not written after the interval")
	}
	// A record is written at once, together with the height.
	id, raw := signed(testKey(50), 100, 99, "0.0001", to(address, amount("1")))
	n.advance(21, 21)
	n.events = []Movement{{ID: id, Height: 21, Block: n.tip.Hash, Raw: raw}}
	before = file()
	check(t, w.Sync())
	if os.SameFile(before, file()) || w.unsaved {
		t.Fatal("record not written")
	}
	n.advance(22, 22)
	check(t, w.Sync())
	path := w.path
	check(t, w.Close())
	x := must(Open(path, testPassword, Config{Network: testNetwork, Backend: n}))
	defer x.Close()
	if h := x.HistoryStatus(); h.Height != 22 || !h.Current {
		t.Fatal("height lost when closing", h)
	}
}

// rangeNode adds the optional range query to a node.
type rangeNode struct{ *chainNode }

func (n rangeNode) Snapshot() (api.Backend, error) {
	b, err := n.chainNode.Snapshot()
	return rangeSnapshot{b.(*chainNode), n.chainNode}, err
}

type rangeSnapshot struct {
	*chainNode
	owner *chainNode
}

func (n rangeSnapshot) MovementsFrom(a Address, height uint64, visit func(Movement) error) error {
	n.owner.ranges++
	return n.Movements(a, func(m Movement) error {
		if m.Height < height {
			return nil
		}
		return visit(m)
	})
}

// An incremental scan must give the same records as a complete one, also after
// reorganizations.
func TestIncrementalScan(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	w, n, address := pool(t)
	node := &chainNode{poolNode: n}
	w.backend = rangeNode{node}
	reference := must(Restore(w.path+".full", testPassword, Config{Network: testNetwork, Backend: node}, testPhrase))
	defer reference.Close()
	mark := byte(0)
	for step := range 120 {
		if n.tip.Height > 3 && random.IntN(5) == 0 {
			// Replace the last blocks with an empty branch.
			fork := n.tip.Height - uint64(1+random.IntN(3))
			n.events = slices.DeleteFunc(n.events, func(m Movement) bool { return m.Height > fork })
			for h := fork + 1; h <= n.tip.Height+1; h++ {
				mark++
				n.hashes[h] = [64]byte{mark, byte(step), 1}
			}
			n.tip.Height++
			n.tip.Hash = n.hashes[n.tip.Height]
		} else {
			mark++
			n.tip.Height++
			n.tip.Hash = [64]byte{mark, byte(step)}
			n.hashes[n.tip.Height] = n.tip.Hash
			if random.IntN(2) == 0 {
				id, raw := signed(testKey(50), uint64(100+step), 5000, "0.0001", to(address, amount("1")))
				n.events = append(n.events, Movement{ID: id, Height: n.tip.Height, Block: n.tip.Hash, Raw: raw})
			}
		}
		if random.IntN(3) == 0 {
			continue
		}
		check(t, w.Sync())
		check(t, reference.Sync())
		if !slices.EqualFunc(w.s.Records, reference.s.Records, Record.equal) {
			t.Fatal("different records", step, len(w.s.Records), len(reference.s.Records))
		}
	}
	if node.ranges < 20 {
		t.Fatal("complete scan after every block", node.ranges)
	}
	// A new address has no stored history, so its first scan is complete.
	node.ranges = 0
	must(w.NewAddress(""))
	n.advance(n.tip.Height+1, 250)
	check(t, w.Sync())
	if node.ranges != 1 || len(w.scanned) != 2 {
		t.Fatal("wrong scan of a new address", node.ranges)
	}
}

func TestRecordEqual(t *testing.T) {
	r := Record{Payments: []Payment{{"a", Amount{1}}}, Raw: []byte{1}}
	if !r.equal(r.clone()) {
		t.Fatal("copy differs")
	}
	v := reflect.TypeFor[Record]()
	for i := range v.NumField() {
		changed := r.clone()
		f := reflect.ValueOf(&changed).Elem().Field(i)
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Uint8, reflect.Uint64:
			f.SetUint(1)
		case reflect.String:
			f.SetString("x")
		case reflect.Array:
			f.Index(0).SetUint(1)
		case reflect.Slice:
			f.Set(reflect.Zero(f.Type()))
		default:
			t.Fatal("unknown kind", f.Kind())
		}
		if r.equal(changed) {
			t.Fatal("field not compared", v.Field(i).Name)
		}
	}
}

func TestIssuance(t *testing.T) {
	w, n, address := pool(t)
	r := must(w.PrepareGenesisWithdrawal(ID{7}, Payment{address, amount("0.5")}, 20))
	if r.Issuance != (ID{7}) || w.History(0, 1)[0].Issuance != (ID{7}) {
		t.Fatal("issuance not stored")
	}
	// Files of earlier versions do not have the new fields.
	s := w.s
	s.Records = slices.Clone(s.Records)
	s.Records[0].Issuance, s.Hash = ID{}, [64]byte{}
	raw := string(must(json.Marshal(s)))
	for _, name := range []string{"Issuance", "Hash"} {
		if slices.Contains(fields(raw), name) {
			t.Fatal("empty field written", name)
		}
	}
	check(t, w.save(s))
	path := w.path
	check(t, w.Close())
	x := must(Open(path, testPassword, Config{Network: testNetwork, Backend: n}))
	defer x.Close()
	if rows := x.History(0, 10); len(rows) != 1 || rows[0].Issuance != (ID{}) || x.HistoryStatus().Current {
		t.Fatal(rows)
	}
	check(t, x.Sync())
	if !x.HistoryStatus().Current {
		t.Fatal("not synchronized")
	}
}

// fields returns the names of a JSON object and of its records.
func fields(raw string) []string {
	var object struct{ Records []map[string]any }
	var all map[string]any
	if err := errors.Join(json.Unmarshal([]byte(raw), &object), json.Unmarshal([]byte(raw), &all)); err != nil {
		panic(err)
	}
	var names []string
	for _, m := range append(object.Records, all) {
		for name := range m {
			names = append(names, name)
		}
	}
	return names
}
