// Pending discovery, incomplete history, categories, errors and sessions.

package wallet

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	api "galben.org/node/walletapi"
)

func TestDiscoveryPending(t *testing.T) {
	n := newNode()
	synchronized := false
	cfg := Config{Network: testNetwork, Backend: n, Synchronized: func() bool { return synchronized }}
	dir := t.TempDir()
	created := must(CreateFromMnemonic(filepath.Join(dir, "created"), testPassword, cfg, testPhrase))
	defer created.Close()
	w := must(Restore(filepath.Join(dir, "restored"), testPassword, cfg, testPhrase))
	defer w.Close()
	if created.Info().DiscoveryPending || !w.Info().DiscoveryPending || !w.HistoryStatus().DiscoveryPending {
		t.Fatal("wrong initial mark")
	}
	check(t, w.Unlock(testPassword, time.Hour))
	n.accounts[must(DecodeAddress(must(entry(must(master(testPhrase)), testNetwork, 2)).Address))] = Account{Available: amount("1")}
	// The node may still be missing blocks, so the search is not final.
	check(t, w.Discover(0, 3))
	if len(w.Addresses()) != 3 || !w.Info().DiscoveryPending {
		t.Fatal("search without the current chain ended the discovery", len(w.Addresses()))
	}
	synchronized = true
	n.failures["Account"] = errTest
	if err := w.Discover(0, 3); !errors.Is(err, errTest) || !w.Info().DiscoveryPending {
		t.Fatal("failed search ended the discovery", err)
	}
	delete(n.failures, "Account")
	calls := 0
	n.before = func(m string) {
		if m == "Account" {
			calls++
			synchronized = calls < 3
		}
	}
	check(t, w.Discover(0, 3))
	if !w.Info().DiscoveryPending {
		t.Fatal("the node lost its peers during the search")
	}
	n.before, synchronized = nil, true
	check(t, w.Discover(0, 3))
	path := w.path
	check(t, w.Close())
	x := must(Open(path, testPassword, cfg))
	defer x.Close()
	if x.Info().DiscoveryPending || len(x.Addresses()) != 3 {
		t.Fatal("completed discovery still pending")
	}
}

func TestDiscoveryDuringNewAddress(t *testing.T) {
	w, n, _ := pool(t)
	entered, release := block(n.fakeNode, "Movements")
	done := make(chan error, 1)
	go func() { done <- w.Discover(3, 2) }()
	<-entered
	label := must(w.NewAddress("mine"))
	check(t, w.SetAddress(0, "first", true))
	close(release)
	check(t, <-done)
	entries := w.Addresses()
	if len(entries) != 4 || entries[1] != label || entries[0].Label != "first" || !entries[0].Archived || w.Info().NextAddressIndex != 4 {
		t.Fatal("changes made during the search were lost", entries)
	}
}

func TestIncompleteHistory(t *testing.T) {
	n := &chainNode{poolNode: &poolNode{fakeNode: newNode()}}
	cfg := Config{Network: testNetwork, Backend: n, CreationHeight: 1000}
	dir := t.TempDir()
	n.advance(1000, 1)
	n.earliest = 900
	created := must(CreateFromMnemonic(filepath.Join(dir, "created"), testPassword, cfg, testPhrase))
	defer created.Close()
	cfg.CreationHeight = 0
	restored := must(Restore(filepath.Join(dir, "restored"), testPassword, cfg, testPhrase))
	defer restored.Close()
	complete := func(w *Wallet, want bool) {
		t.Helper()
		check(t, w.Sync())
		if w.HistoryStatus().Complete != want {
			t.Fatal("wrong completeness", want)
		}
	}
	complete(created, true)
	complete(restored, false)
	// Normal pruning never passes the last block that the wallet has seen.
	n.advance(1500, 2)
	n.earliest = 1001
	complete(created, true)
	n.advance(3000, 3)
	n.earliest = 1501
	complete(created, true)
	// This time the wallet was closed for too long.
	n.advance(5000, 4)
	n.earliest = 3002
	complete(created, false)
	n.advance(5001, 5)
	complete(created, false)
	// A node with every block supplies what was missing.
	n.earliest = 0
	check(t, created.Close())
	created = must(Open(filepath.Join(dir, "created"), testPassword, cfg))
	defer created.Close()
	if created.HistoryStatus().Complete {
		t.Fatal("gap forgotten")
	}
	n.advance(5002, 6)
	complete(created, true)
	complete(restored, true)
	// An address found later may have used the blocks that are gone.
	n.earliest = 4000
	check(t, restored.Unlock(testPassword, time.Hour))
	check(t, restored.Discover(1, 1))
	if restored.HistoryStatus().Complete {
		t.Fatal("history of a new address assumed")
	}
}

func TestCategorize(t *testing.T) {
	w, n, first := pool(t)
	second := must(w.NewAddress("")).Address
	outside := must(EncodeAddress(Address{9}))
	ctx := api.Context{ChainID: testNetwork.ChainID, PreviousBlockHash: [64]byte{3}, PublicKey: testKey(3).PublicKey()}
	event := func(tx api.Transaction) ID {
		id := must(ctx.Hash(tx))
		n.events = append(n.events, Movement{ID: id, Height: 1, Block: [64]byte{3}, Raw: must(api.Marshal(tx))})
		return id
	}
	unsigned := func(index, ts uint64, rs ...api.Recipient) api.Transaction {
		tx := must(api.Payment(ts, 20, testKey(index).PublicKey(), rs, amount("0.0001")))
		check(t, ctx.Sign(tx, testKey(index)))
		return tx
	}
	deposit := must(api.Deposit(testKey(0).PublicKey(), amount("5"), amount("0.0001")))
	check(t, ctx.Sign(deposit, testKey(0)))
	want := map[ID]struct {
		category Category
		amount   string
	}{
		event(unsigned(50, 1, to(first, amount("2")), to(outside, amount("7")))):                                                             {CategoryReceived, "2"},
		event(unsigned(0, 2, to(outside, amount("3")))):                                                                                      {CategorySent, "3"},
		event(unsigned(0, 3, to(outside, amount("3")), to(second, amount("1")))):                                                             {CategorySent, "3"},
		event(unsigned(0, 4, to(second, amount("1.5")))):                                                                                     {CategoryInternal, "1.5"},
		event(must(api.Withdrawal(5, 20, ID{1}, to(first, amount("0.25"))))):                                                                 {CategoryGenesisWithdrawal, "0.25"},
		event(&api.BlockSubsidy{Version: 1, Type: api.TypeBlockSubsidy, RecipientAddress: must(DecodeAddress(first)), Amount: amount("10")}): {CategoryReward, "10"},
		event(&api.FeePayment{Version: 1, Type: api.TypeFeePayment, RecipientAddress: must(DecodeAddress(first)), Amount: amount("0.0002")}): {CategoryReward, "0.0002"},
		event(deposit): {CategoryStake, "5"},
	}
	// The fake node only selects by address the most common types.
	n.advance(1, 3)
	w.backend = everyMovement{n}
	check(t, w.Sync())
	rows := w.History(0, 100)
	if len(rows) != len(want) {
		t.Fatal("missing records", len(rows), len(want))
	}
	for _, r := range rows {
		category, value := w.Categorize(r)
		if x := want[r.ID]; category != x.category || value != amount(x.amount) {
			t.Fatal(category, value, x)
		}
	}
}

// everyMovement returns all the movements for any address.
type everyMovement struct{ *poolNode }

func (n everyMovement) Movements(_ Address, visit func(Movement) error) error {
	for _, m := range n.events {
		if err := visit(m); err != nil {
			return err
		}
	}
	return nil
}

func TestInputErrors(t *testing.T) {
	w, _, address := pool(t)
	outside := must(EncodeAddress(Address{9}))
	transfer := func(address, value, fee string) error {
		_, err := w.PrepareTransfer(Request{Payments: []Payment{{outside, amount("1")}, {address, amount(value)}}, Fee: amount(fee), ValidUntilHeight: 5})
		return err
	}
	_, withdrawal := w.PrepareGenesisWithdrawal(ID{1}, Payment{outside, amount("1")}, 5)
	_, small := w.PrepareGenesisWithdrawal(ID{1}, Payment{address, amount("0.00001")}, 5)
	_, unknown := w.Balance(outside)
	_, parsed := ParseAmount("0.000000001")
	_, decoded := DecodeAddress("glb1")
	_, phrase := Restore(filepath.Join(t.TempDir(), "x"), testPassword, Config{Network: testNetwork}, strings.Repeat("abandon ", 24))
	for name, x := range map[string]struct{ got, want error }{
		"wrong address":      {transfer("glb1", "1", "0.0001"), ErrAddress},
		"repeated address":   {transfer(outside, "1", "0.0001"), ErrAddress},
		"small amount":       {transfer(address, "0.00000001", "0.0001"), ErrAmount},
		"high fee":           {transfer(address, "1", "1"), ErrFee},
		"no fee":             {transfer(address, "1", "0"), ErrFee},
		"foreign withdrawal": {withdrawal, ErrAddress},
		"small withdrawal":   {small, ErrAmount},
		"unknown balance":    {unknown, ErrAddress},
		"amount text":        {parsed, ErrAmount},
		"address text":       {decoded, ErrAddress},
		"phrase":             {phrase, ErrMnemonic},
	} {
		if !errors.Is(x.got, x.want) || !errors.Is(x.got, ErrInvalid) {
			t.Fatal(name, x.got)
		}
		for _, other := range []error{ErrAddress, ErrAmount, ErrFee, ErrMnemonic} {
			if other != x.want && errors.Is(x.got, other) {
				t.Fatal(name, "matches", other)
			}
		}
	}
}

func TestStakingWithPayments(t *testing.T) {
	w, n, address := pool(t)
	w.Lock()
	producer := testKey(3).PublicKey()
	policy := StakePolicy{true, []PublicKey{producer}, address, amount("5"), amount("0.0001"), Amount{}, time.Now().Add(time.Hour)}
	check(t, w.UnlockStaking(testPassword, policy))
	request := StakeRequest{testNetwork, n.tip.Hash, producer, address, amount("5"), amount("0.0001")}
	until, open := w.Staking()
	if w.Mode() != StakingOnly || !open || time.Until(until) > time.Hour {
		t.Fatal("staking session not open")
	}
	check(t, w.Unlock(testPassword, time.Hour))
	if w.Mode() != Unlocked {
		t.Fatal("full session hidden", w.Mode())
	}
	must(pay(w, address, 100, 20, "1", "0.0001"))
	must(w.AuthorizeAutomaticStake(request))
	// The end of the full session leaves the staking one.
	w.session.Lock()
	w.deadline = time.Now().Add(-time.Second)
	w.session.Unlock()
	if w.Mode() != StakingOnly {
		t.Fatal("staking stopped with the payment", w.Mode())
	}
	if _, err := pay(w, address, 101, 20, "1", "0.0001"); !errors.Is(err, ErrLocked) {
		t.Fatal("staking session signed a payment", err)
	}
	n.advance(1, 1)
	request.Parent = n.tip.Hash
	must(w.AuthorizeAutomaticStake(request))
	// Neither session gives the rights of the other one.
	check(t, w.Unlock(testPassword, time.Hour))
	w.session.Lock()
	w.staking.wall = time.Now().Round(0).Add(-time.Second)
	w.session.Unlock()
	n.advance(2, 2)
	request.Parent = n.tip.Hash
	if _, err := w.AuthorizeAutomaticStake(request); !errors.Is(err, ErrLocked) {
		t.Fatal("full session used without a policy", err)
	}
	check(t, w.UnlockStaking(testPassword, StakePolicy{true, []PublicKey{producer}, address, amount("5"), amount("0.0001"), Amount{}, time.Now().Add(time.Hour)}))
	w.LockPayments()
	if _, open := w.Staking(); !open || w.Mode() != StakingOnly {
		t.Fatal("LockPayments ended the staking session")
	}
	w.Lock()
	if _, open := w.Staking(); open || w.Mode() != Locked {
		t.Fatal("Lock left a session open")
	}
	// LockStaking is the opposite, and it also cancels an unlock in progress.
	check(t, w.Unlock(testPassword, time.Hour))
	check(t, w.UnlockStaking(testPassword, StakePolicy{true, []PublicKey{producer}, address, amount("5"), amount("0.0001"), Amount{}, time.Now().Add(time.Hour)}))
	locks := w.lockCount()
	w.LockStaking()
	if _, open := w.Staking(); open || w.Mode() != Unlocked || w.policy.Enabled {
		t.Fatal("LockStaking kept the staking session or ended the full one")
	}
	if _, err := w.AuthorizeAutomaticStake(request); !errors.Is(err, ErrLocked) {
		t.Fatal("deposit signed after LockStaking", err)
	}
	w.mu.Lock()
	err := w.unlock(testPassword, time.Hour, StakingOnly, StakePolicy{}, locks)
	w.mu.Unlock()
	if !errors.Is(err, ErrLocked) {
		t.Fatal("LockStaking did not cancel the unlock in progress", err)
	}
}

func TestAuthenticate(t *testing.T) {
	w, _, _ := pool(t)
	w.Lock()
	check(t, w.Authenticate(testPassword))
	if err := w.Authenticate([]byte("wrong")); !errors.Is(err, ErrAuth) || w.Mode() != Locked {
		t.Fatal(err)
	}
	check(t, w.Close())
	if err := w.Authenticate(testPassword); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
}
