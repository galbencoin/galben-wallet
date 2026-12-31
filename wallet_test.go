// Derivation, storage and complete payment cycle of a wallet.

package wallet

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	api "galben.org/node/walletapi"
)

var testNetwork = Network{ChainID: [32]byte{1}, Genesis: [64]byte{2}}
var testPhrase = strings.Repeat("abandon ", 23) + "art"
var testPassword = []byte("public-test-password")

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func amount(s string) Amount { return must(ParseAmount(s)) }

type fakeNode struct {
	tip Tip
	accounts map[Address]Account
	events []Movement
	frames [][]byte
	hashes map[uint64][64]byte
	// failures holds the error returned by each method.
	failures map[string]error
	// before runs at the start of each call and can block it.
	before func(method string)
}

func (n *fakeNode) call(method string) error {
	if n.before != nil {
		n.before(method)
	}
	return n.failures[method]
}

// advance activates a block and keeps the hashes below it.
func (n *fakeNode) advance(height uint64, hash byte) {
	n.tip.Height, n.tip.Hash = height, [64]byte{hash}
	n.hashes[height] = n.tip.Hash
}

func newNode() *fakeNode {
	return &fakeNode{tip: Tip{Network: testNetwork, Hash: testNetwork.Genesis}, accounts: make(map[Address]Account),
		hashes: make(map[uint64][64]byte), failures: make(map[string]error)}
}

func (n *fakeNode) Tip() (Tip, error) {
	err := n.call("Tip")
	return n.tip, err
}
func (n *fakeNode) Account(a Address) (Account, error) { return n.accounts[a], n.call("Account") }
func (n *fakeNode) Reserve(ID) (Amount, error) { return amount("1"), n.call("Reserve") }
func (n *fakeNode) ActiveHash(height uint64) ([64]byte, error) {
	if height == n.tip.Height {
		return n.tip.Hash, n.call("ActiveHash")
	}
	return n.hashes[height], n.call("ActiveHash")
}
func (n *fakeNode) Movements(a Address, visit func(Movement) error) error {
	if err := n.call("Movements"); err != nil {
		return err
	}
	for _, m := range n.events {
		if !involves(m.Raw, a) {
			continue
		}
		if err := visit(m); err != nil {
			return err
		}
	}
	return nil
}
func (n *fakeNode) Submit(raw []byte) error {
	n.frames = append(n.frames, raw)
	return n.call("Submit")
}

func involves(raw []byte, a Address) bool {
	switch t := must(api.Unmarshal(raw)).(type) {
	case *api.Transfer:
		return api.AddressOf(t.SenderPublicKey) == a || t.RecipientAddress == a
	case *api.BatchTransfer:
		return api.AddressOf(t.SenderPublicKey) == a ||
			slices.ContainsFunc(t.Recipients, func(r api.Recipient) bool { return r.RecipientAddress == a })
	case *api.GenesisWithdrawal:
		return t.RecipientAddress == a
	}
	return false
}

func fixture(t *testing.T) (*Wallet, *fakeNode, string) {
	t.Helper()
	n := newNode()
	path := filepath.Join(t.TempDir(), "test.glbwallet")
	w := must(Restore(path, testPassword, Config{Network: testNetwork, Backend: n}, testPhrase))
	t.Cleanup(func() { _ = w.Close() })
	address := w.Addresses()[0].Address
	n.accounts[must(DecodeAddress(address))] = Account{Available: amount("10")}
	return w, n, address
}

func TestDerivation(t *testing.T) {
	seed := must(master(testPhrase))
	key := must(child(seed, testNetwork, 0))
	if hex.EncodeToString(key[:]) != "ca8aea8bd0acb792350bcd5064202409faba7645994ec7fc267ab10744d7ea63" {
		t.Fatal("wrong child seed")
	}
	n := testNetwork
	n.ChainID[0]++
	if key == must(child(seed, n, 0)) || key == must(child(seed, testNetwork, 1)) {
		t.Fatal("domain collision")
	}
	if _, err := master(strings.Repeat("abandon ", 24)); err == nil {
		t.Fatal("bad checksum accepted")
	}
	if _, err := ParseAmount("0.000000015"); err == nil {
		t.Fatal("inexact payment")
	}
}

func TestStorage(t *testing.T) {
	w, n, first := fixture(t)
	cfg := Config{Network: testNetwork, Backend: n}
	if _, err := Open(w.path, testPassword, cfg); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if w.Mode() != Locked {
		t.Fatal("open session")
	}
	if _, err := w.NewAddress(""); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
	check(t, w.Unlock(testPassword, 0))
	second := must(w.NewAddress("savings"))
	check(t, w.SetAddress(1, "cold", true))
	path := w.path
	check(t, w.Backup(path+".bak"))
	if w.Backup(path+".bak") == nil {
		t.Fatal("backup overwritten")
	}
	next := []byte("new-test-password")
	check(t, w.ChangePassword(testPassword, next))
	if w.Mode() != Locked {
		t.Fatal("password change did not lock")
	}
	check(t, w.Close())
	if _, err := Open(path, testPassword, cfg); !errors.Is(err, ErrAuth) {
		t.Fatal(err)
	}
	fresh := must(Open(path, next, cfg))
	entries := fresh.Addresses()
	if entries[0].Address != first || entries[1].Address != second.Address || !entries[1].Archived {
		t.Fatal(entries)
	}
	check(t, fresh.Unlock(next, time.Millisecond))
	time.Sleep(10*time.Millisecond)
	if fresh.Mode() != Locked {
		t.Fatal("unlock timeout")
	}
	check(t, fresh.Close())
	raw := must(os.ReadFile(path))
	if bytes.Contains(raw, []byte(first)) || bytes.Contains(raw, must(master(testPhrase))) {
		t.Fatal("plaintext leak")
	}
	raw[len(raw)/2] ^= 1
	check(t, os.WriteFile(path, raw, 0600))
	if _, err := Open(path, next, cfg); err == nil {
		t.Fatal("corrupt wallet accepted")
	}
	restored := must(Restore(path+".new", testPassword, cfg, testPhrase))
	defer restored.Close()
	check(t, restored.Unlock(testPassword, 0))
	n.accounts[must(DecodeAddress(second.Address))] = Account{Locked: amount("2")}
	check(t, restored.Discover(0, 3))
	if restored.Addresses()[1].Address != second.Address {
		t.Fatal("recovery mismatch")
	}
}

func TestTransferLifecycle(t *testing.T) {
	w, n, src := fixture(t)
	check(t, w.Unlock(testPassword, 0))
	dst := must(EncodeAddress(Address{99}))
	p := must(w.PrepareTransfer(Request{Payments: []Payment{{dst, amount("3")}}, Fee: amount("0.00000001"), ValidUntilHeight: 5}))
	parts := p.Parts()
	parts[0].Raw[0] ^= 1
	r := must(w.SignTransfer(p))[0]
	tx := must(api.Unmarshal(r.Raw))
	ctx := api.Context{ChainID: testNetwork.ChainID}
	check(t, ctx.Verify(tx, tx.(*api.Transfer).SenderPublicKey))
	if _, err := w.SignTransfer(p); err == nil {
		t.Fatal("plan reused")
	}
	check(t, w.BroadcastTransfer(r.ID))
	if !bytes.Equal(n.frames[0], r.Raw) {
		t.Fatal("wire data changed")
	}
	change := must(w.PrepareFeeChange(r.ID, amount("0.00000002")))
	replacement := must(w.SignTransfer(change))[0]
	if replacement.Until != r.Until || replacement.Timestamp != r.Timestamp || replacement.ID == r.ID {
		t.Fatal("bad replacement")
	}
	if must(w.Balance(src)).Spendable != amount("6.99999998") {
		t.Fatal("reservation error")
	}
	n.tip.Height, n.tip.Hash = 1, [64]byte{3}
	n.events = []Movement{{ID: r.ID, Height: 1, Block: n.tip.Hash, Raw: r.Raw}}
	check(t, w.Sync())
	if must(w.Balance(src)).PendingOutgoing != (Amount{}) {
		t.Fatal("still reserved")
	}
	n.events = nil
	n.tip.Hash = [64]byte{4}
	check(t, w.Sync())
	if must(w.Balance(src)).PendingOutgoing != amount("3.00000002") {
		t.Fatal("lost reservation after reorg")
	}
	n.tip.Height = 5
	check(t, w.Sync())
	if must(w.Balance(src)).PendingOutgoing != (Amount{}) {
		t.Fatal("expired reservation")
	}
}

func TestSplitBatchAndWatch(t *testing.T) {
	w, n, src := fixture(t)
	check(t, w.Unlock(testPassword, 0))
	second := must(w.NewAddress(""))
	n.accounts[must(DecodeAddress(second.Address))] = Account{Available: amount("5")}
	dst := must(EncodeAddress(Address{5}))
	other := must(EncodeAddress(Address{6}))
	p := must(w.PrepareTransfer(Request{Payments: []Payment{{dst, amount("2")}, {other, amount("10")}}, Fee: amount("0.00000001"), ValidUntilHeight: 3}))
	if len(p.Parts()) != 2 || must(p.TotalFee()) != amount("0.00000002") {
		t.Fatal("bad split")
	}
	if len(must(w.SignTransfer(p))) != 2 {
		t.Fatal("missing signatures")
	}
	path := w.path
	check(t, w.Close())
	reopened := must(Open(path, testPassword, Config{Network: testNetwork, Backend: n}))
	defer reopened.Close()
	if must(reopened.Balance("")).Spendable != amount("2.99999998") {
		t.Fatal("lost pending debit")
	}
	watch := must(CreateWatchOnly(path+".watch", testPassword, Config{Network: testNetwork, Backend: n}, []string{src}))
	defer watch.Close()
	if watch.Mode() != WatchOnly || watch.Unlock(testPassword, 0) == nil {
		t.Fatal("watch-only signing")
	}
	if must(watch.Balance("")).Available != amount("10") {
		t.Fatal("watch-only balance")
	}
	n.tip.Network.Genesis[0]++
	if _, err := watch.Balance(""); !errors.Is(err, ErrNetwork) {
		t.Fatal(err)
	}
}

func TestMinimumPayment(t *testing.T) {
	w, n, src := fixture(t)
	check(t, w.Unlock(testPassword, 0))
	second := must(w.NewAddress("")).Address
	n.accounts[must(DecodeAddress(second))] = Account{Available: amount("5")}
	dst, other := must(EncodeAddress(Address{5})), must(EncodeAddress(Address{6}))
	fee := amount("0.00000001")
	prepare := func(payments ...Payment) (Plan, error) {
		return w.PrepareTransfer(Request{Payments: payments, Fee: fee, ValidUntilHeight: 3})
	}
	for value, want := range map[string]error{"0": ErrInvalid, "0.00009999": ErrInvalid, "0.0001": nil} {
		if _, err := prepare(Payment{dst, amount("1")}, Payment{other, amount(value)}); !errors.Is(err, want) {
			t.Fatal("transfer", value, err)
		}
		if _, err := w.PrepareGenesisWithdrawal(ID{1}, Payment{src, amount(value)}, 3); !errors.Is(err, want) {
			t.Fatal("withdrawal", value, err)
		}
	}
	// The first source has 10 GLB, including its fee. No part can be too small.
	for _, tc := range []struct {
		payments []Payment
		want [][]string
	}{
		{[]Payment{{dst, amount("9.99999999")}}, [][]string{{"9.99999999"}}},
		{[]Payment{{dst, amount("10")}}, [][]string{{"9.9999"}, {"0.0001"}}},
		{[]Payment{{dst, amount("9.99995")}, {other, amount("1")}}, [][]string{{"9.99995"}, {"1"}}},
		{[]Payment{{dst, amount("9.9998")}, {other, amount("0.0003")}}, [][]string{{"9.9998", "0.00019999"}, {"0.00010001"}}},
	} {
		parts := must(prepare(tc.payments...)).Parts()
		if len(parts) != len(tc.want) {
			t.Fatal("parts", len(parts), tc.want)
		}
		for i, r := range parts {
			if len(r.Payments) != len(tc.want[i]) {
				t.Fatal("payments", r.Payments, tc.want[i])
			}
			for j, p := range r.Payments {
				if p.Amount != amount(tc.want[i][j]) {
					t.Fatal("split", p.Amount, tc.want[i][j])
				}
			}
		}
	}
	if _, err := prepare(Payment{dst, amount("15")}); !errors.Is(err, ErrFunds) {
		t.Fatal(err)
	}
}

func TestStakeAndGenesis(t *testing.T) {
	w, n, src := fixture(t)
	fee := amount("0.00000001")
	pk := must(derive(must(master(testPhrase)), testNetwork, 3)).PublicKey()
	req := StakeRequest{testNetwork, n.tip.Hash, pk, src, amount("2"), fee}
	policy := StakePolicy{true, []PublicKey{pk}, src, amount("3"), fee, amount("1"), time.Now().Add(time.Minute)}
	check(t, w.UnlockStaking(testPassword, policy))
	policy.AllowedProducers[0] = PublicKey{}
	if _, err := w.PrepareTransfer(Request{}); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
	raw := must(w.AuthorizeAutomaticStake(req))
	tx := must(api.Unmarshal(raw))
	ctx := api.Context{ChainID: testNetwork.ChainID, PreviousBlockHash: req.Parent, PublicKey: pk}
	check(t, ctx.Verify(tx, tx.(*api.StakeDeposit).SenderPublicKey))
	req.Amount = amount("1")
	if _, err := w.AuthorizeAutomaticStake(req); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	req.Producer[0] ^= 1
	if _, err := w.AuthorizeAutomaticStake(req); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
	w.Lock()
	r := must(w.PrepareGenesisWithdrawal(ID{1}, Payment{src, amount("1")}, 3))
	check(t, w.BroadcastGenesisWithdrawal(r.ID))
	if len(n.frames) != 1 || r.Fee != (Amount{}) {
		t.Fatal("invalid withdrawal")
	}
}

func TestAddressVectors(t *testing.T) {
	var v struct {
		Phrase, ChainID string
		Vectors []struct {
			Index uint64
			ChildSeed, Address string
		}
	}
	check(t, json.Unmarshal(must(os.ReadFile("testdata/derivation-v1.json")), &v))
	if v.ChainID != hex.EncodeToString(testNetwork.ChainID[:]) || len(v.Vectors) != 4 {
		t.Fatal("invalid fixture")
	}
	seed := must(master(v.Phrase))
	for _, row := range v.Vectors {
		key := must(child(seed, testNetwork, row.Index))
		e := must(entry(seed, testNetwork, row.Index))
		if hex.EncodeToString(key[:]) != row.ChildSeed || e.Address != row.Address {
			t.Fatalf("derivation mismatch at index %d", row.Index)
		}
	}
}

func TestCreateAndRecover(t *testing.T) {
	base := t.TempDir()
	cfg := Config{Network: testNetwork}
	w, phrase, err := Create(filepath.Join(base, "a"), testPassword, cfg)
	check(t, err)
	defer w.Close()
	if len(strings.Fields(phrase)) != 24 {
		t.Fatal("wrong word count")
	}
	r := must(Restore(filepath.Join(base, "b"), testPassword, cfg, phrase))
	defer r.Close()
	if w.Addresses()[0] != r.Addresses()[0] {
		t.Fatal("recovery failed")
	}
}

type poolNode struct {
	*fakeNode
	raw [][]byte
}

func (n *poolNode) Pending(visit func([]byte) error) error {
	if err := n.call("Pending"); err != nil {
		return err
	}
	for _, raw := range n.raw {
		if err := visit(raw); err != nil {
			return err
		}
	}
	return nil
}

func TestMempoolIncoming(t *testing.T) {
	w, n, address := fixture(t)
	sk := must(derive(must(master(testPhrase)), testNetwork, 7))
	to := api.Recipient{RecipientAddress: must(DecodeAddress(address)), Amount: amount("2")}
	tx := must(api.Payment(100, 4, sk.PublicKey(), []api.Recipient{to}, amount("0.00000001")))
	ctx := api.Context{ChainID: testNetwork.ChainID}
	check(t, ctx.Sign(tx, sk))
	node := &poolNode{n, [][]byte{must(api.Marshal(tx))}}
	w.backend = node
	check(t, w.Sync())
	b := must(w.Balance(""))
	if b.PendingIncoming != amount("2") || b.Spendable != amount("10") {
		t.Fatal("pending funds included in spendable balance")
	}
	node.raw = nil
	check(t, w.Sync())
	if must(w.Balance("")).PendingIncoming != (Amount{}) {
		t.Fatal("stale transaction")
	}
}

func TestPendingHistoryPagination(t *testing.T) {
	w, _, _ := fixture(t)
	w.s.Height = 3
	w.s.Records = []Record{
		{ID: ID{1}, Status: StatusPending, Raw: []byte{1}},
		{ID: ID{2}, Status: StatusPrepared, Local: true},
		{ID: ID{3}, Status: StatusConfirmed, Height: 2, Local: true},
		{ID: ID{4}, Status: StatusExpired, Local: true},
		{ID: ID{5}, Status: StatusOrphaned},
		{ID: ID{6}, Status: StatusOrphaned, Local: true},
		{ID: ID{7}, Status: StatusRejected, Local: true},
		{ID: ID{8}, Status: StatusSigned, Local: true},
		{ID: ID{9}, Status: StatusReplaced, Local: true},
	}
	w.publish()
	page := w.PendingHistory(0, 2)
	if len(page) != 2 || page[0].ID != (ID{8}) || page[1].ID != (ID{7}) {
		t.Fatal(page)
	}
	page = w.PendingHistory(2, 100)
	if len(page) != 3 || page[0].ID != (ID{6}) || page[1].ID != (ID{2}) || page[2].ID != (ID{1}) {
		t.Fatal(page)
	}
	page[2].Raw[0] = 2
	if w.PendingHistory(4, 1)[0].Raw[0] != 1 || len(w.PendingHistory(5, 1)) != 0 ||
		len(w.PendingHistory(-1, 1)) != 0 || len(w.PendingHistory(0, 0)) != 0 {
		t.Fatal("incorrect page or mutable record")
	}
	history := w.History(0, 100)
	if len(history) != 9 || history[8].Confirmations != 2 {
		t.Fatal(history)
	}
}

func TestOfflineWalletBackendRequired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "offline.wallet")
	w := must(Restore(path, testPassword, Config{Network: testNetwork}, testPhrase))
	defer w.Close()
	check(t, w.Unlock(testPassword, time.Minute))
	first := w.Addresses()[0]
	next := must(w.NewAddress(""))
	if first.Address == next.Address || next.Index != 1 {
		t.Fatal("offline derivation failed")
	}
	height, rows := w.CachedHistory(0, 100)
	if height != 0 || len(rows) != 0 {
		t.Fatal(height, rows)
	}
	if err := w.Sync(); !errors.Is(err, ErrBackend) {
		t.Fatal("offline sync", err)
	}
	if _, err := w.Balance(""); !errors.Is(err, ErrBackend) {
		t.Fatal("offline balance", err)
	}
	if _, err := w.PrepareTransfer(Request{Source: first.Address, Payments: []Payment{{Address: next.Address, Amount: amount("1")}}, Fee: amount("0.00000001"), ValidUntilHeight: 10}); !errors.Is(err, ErrBackend) {
		t.Fatal("offline transfer preparation", err)
	}
	if _, err := w.PrepareGenesisWithdrawal(ID{1}, Payment{first.Address, amount("1")}, 10); !errors.Is(err, ErrBackend) {
		t.Fatal("offline withdrawal", err)
	}
	if err := w.BroadcastTransfer(ID{1}); !errors.Is(err, ErrBackend) {
		t.Fatal("offline broadcast", err)
	}
	if err := w.BroadcastGenesisWithdrawal(ID{1}); !errors.Is(err, ErrBackend) {
		t.Fatal("offline withdrawal broadcast", err)
	}
	if _, err := w.AuthorizeStake(StakeRequest{}); !errors.Is(err, ErrBackend) {
		t.Fatal("offline stake", err)
	}
	w.Lock()
	if w.Mode() != Locked {
		t.Fatal("offline wallet not locked")
	}
}
