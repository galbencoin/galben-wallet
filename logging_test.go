// Messages of a wallet must not contain any of its private data.

package wallet

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestWalletLogging(t *testing.T) {
	n := newNode()
	path := filepath.Join(t.TempDir(), "private.glbwallet")
	var logs bytes.Buffer
	cfg := Config{Network: testNetwork, Backend: n, Logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	w := must(Restore(path, testPassword, cfg, testPhrase))
	src := w.Addresses()[0].Address
	n.accounts[must(DecodeAddress(src))] = Account{Available: amount("10")}
	check(t, w.Unlock(testPassword, time.Hour))
	next := must(w.NewAddress("private label"))
	r := must(pay(w, src, 1, 5, "3.14159265", "0.00000001"))
	check(t, w.BroadcastTransfer(r.ID))
	n.advance(1, 3)
	n.events = []Movement{{ID: r.ID, Height: 1, Block: n.tip.Hash, Raw: r.Raw}}
	check(t, w.Sync())
	check(t, w.Close())
	w = must(Open(path, testPassword, cfg))
	check(t, w.Close())
	got := logs.String()
	for _, want := range []string{
		"[wallet] Wallet created", "[wallet] Session unlocked", "[wallet] Address added", "[wallet] Transfer signed", "[wallet] Transaction submitted to the node",
		"[wallet] History synchronized", "[wallet] Wallet file decrypted",
	} {
		if strings.Count(got, want) != 1 {
			t.Fatal(want, got)
		}
	}
	for _, secret := range []string{src, next.Address, "private", "3.14159265", hex.EncodeToString(r.ID[:]), string(testPassword), "abandon", path} {
		if strings.Contains(got, secret) {
			t.Fatal(secret, got)
		}
	}
}

func TestScanProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		w := &Wallet{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
		s := w.scan("[wallet] Testing")
		time.Sleep(time.Second)
		s.step(1, 3)
		s.finish("[wallet] Short operation")
		if logs.Len() != 0 {
			t.Fatal(logs.String())
		}
		time.Sleep(progressInterval)
		s.step(2, 3)
		s.finish("[wallet] Long operation", "height", 7)
		var row struct {
			Msg         string
			Done, Total uint64
			Percent     float64
			Height      uint64
		}
		d := json.NewDecoder(&logs)
		if err := d.Decode(&row); err != nil || row.Msg != "[wallet] Testing" || row.Done != 2 || row.Total != 3 || row.Percent != 66.66 {
			t.Fatal(row, err)
		}
		if err := d.Decode(&row); err != nil || row.Msg != "[wallet] Long operation" || row.Height != 7 || d.More() {
			t.Fatal(row, err)
		}
	})
}

func TestTransactionStatusLogging(t *testing.T) {
	n := newNode()
	var logs bytes.Buffer
	cfg := Config{Network: testNetwork, Backend: n, Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	w := must(Restore(filepath.Join(t.TempDir(), "test.glbwallet"), testPassword, cfg, testPhrase))
	defer w.Close()
	src := w.Addresses()[0].Address
	n.accounts[must(DecodeAddress(src))] = Account{Available: amount("10")}
	next := func(level, kind, previous, status string) {
		t.Helper()
		var row struct {
			Level, Msg, Type, Previous, Status string
			Transactions                       int
		}
		if err := json.Unmarshal(logs.Bytes(), &row); err != nil || row.Msg != "[wallet] Transaction status changed" || row.Level != level ||
			row.Type != kind || row.Previous != previous || row.Status != status || row.Transactions != 1 {
			t.Fatal(logs.String(), err)
		}
		logs.Reset()
	}
	withdraw := func(until uint64) Record {
		t.Helper()
		r := must(w.PrepareGenesisWithdrawal(ID{1}, Payment{src, amount("1")}, until))
		check(t, w.BroadcastGenesisWithdrawal(r.ID))
		return r
	}
	r := withdraw(3)
	// The submission alone settles nothing.
	if logs.Len() != 0 {
		t.Fatal(logs.String())
	}
	n.advance(1, 3)
	n.events = []Movement{{ID: r.ID, Height: 1, Block: n.tip.Hash, Raw: r.Raw}}
	check(t, w.Sync())
	next("INFO", "genesis_withdrawal", "pending", "confirmed")
	// A second scan of the same tip repeats no message.
	check(t, w.Sync())
	if logs.Len() != 0 {
		t.Fatal(logs.String())
	}
	check(t, w.Unlock(testPassword, time.Hour))
	payment := must(pay(w, src, 1, 2, "1", "0.00000001"))
	check(t, w.BroadcastTransfer(payment.ID))
	n.advance(2, 4)
	check(t, w.Sync())
	next("WARN", "transfer", "pending", "expired")
}
