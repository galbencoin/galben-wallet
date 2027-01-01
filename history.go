package wallet

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"math/big"
	"slices"
	"sync"
	"time"

	api "galben.org/node/walletapi"
)

// TransactionStatus is the state of a record from the point of view of the
// wallet.
type TransactionStatus string

// Possible states. The README explains the transitions.
const (
	StatusPrepared TransactionStatus = "prepared"
	StatusSigned TransactionStatus = "signed"
	StatusPending TransactionStatus = "pending"
	StatusConfirmed TransactionStatus = "confirmed"
	StatusExpired TransactionStatus = "expired"
	StatusRejected TransactionStatus = "rejected"
	StatusReplaced TransactionStatus = "replaced"
	StatusOrphaned TransactionStatus = "orphaned"
)

// Payment is one recipient with its amount.
type Payment struct {
	Address string
	Amount Amount
}

// Record is a transaction that affects the wallet. The versions of a payment
// with different fees have the same Group. Debit is the total cost for the
// source. Issuance is the origin of a genesis withdrawal. The records of
// earlier versions do not have it.
type Record struct {
	ID, Group ID
	Status TransactionStatus
	Type uint8
	Source string
	Payments []Payment
	Fee, Debit Amount
	Timestamp, Until, Height, Confirmations uint64
	Block [64]byte
	Issuance ID `json:",omitzero"`
	Local, Internal bool
	// Raw is empty in records that this wallet did not create.
	Raw []byte
}

// clone returns a copy that shares no memory with the record.
func (r Record) clone() Record {
	r.Raw = bytes.Clone(r.Raw)
	r.Payments = slices.Clone(r.Payments)
	return r
}

// equal compares every field.
func (r Record) equal(o Record) bool {
	return r.ID == o.ID && r.Group == o.Group && r.Status == o.Status && r.Type == o.Type && r.Source == o.Source &&
		slices.Equal(r.Payments, o.Payments) && r.Fee == o.Fee && r.Debit == o.Debit && r.Timestamp == o.Timestamp && r.Until == o.Until &&
		r.Height == o.Height && r.Confirmations == o.Confirmations && r.Block == o.Block && r.Issuance == o.Issuance &&
		r.Local == o.Local && r.Internal == o.Internal && bytes.Equal(r.Raw, o.Raw)
}

// internal reports whether every address of a payment belongs to the wallet.
func (r Record) internal(owns func(string) bool) bool {
	return len(r.Payments) != 0 && owns(r.Source) &&
		!slices.ContainsFunc(r.Payments, func(p Payment) bool { return !owns(p.Address) })
}

// owns reports whether an address belongs to the wallet.
func (s state) owns(address string) bool {
	for _, e := range s.Entries {
		if address == e.Address {
			return true
		}
	}
	return false
}

// addresses returns the owned addresses as a set.
func (s state) addresses() map[string]bool {
	owned := make(map[string]bool, len(s.Entries))
	for _, e := range s.Entries {
		owned[e.Address] = true
	}
	return owned
}

// describe extracts a record from an encoded transaction.
func describe(s state, id ID, raw []byte) (Record, error) {
	tx, err := api.Unmarshal(raw)
	if err != nil {
		return Record{}, err
	}
	r := Record{ID: id, Group: id, Type: tx.TypeCode()}
	add := func(address Address, amount Amount) {
		name, _ := api.Encode(address)
		r.Payments = append(r.Payments, Payment{name, amount})
	}
	switch t := tx.(type) {
	case *api.Transfer:
		r.Source, _ = api.Encode(api.AddressOf(t.SenderPublicKey))
		r.Timestamp, r.Until, r.Fee = t.Timestamp, t.ValidUntilHeight, t.Fee
		add(t.RecipientAddress, t.Amount)
	case *api.BatchTransfer:
		r.Source, _ = api.Encode(api.AddressOf(t.SenderPublicKey))
		r.Timestamp, r.Until, r.Fee = t.Timestamp, t.ValidUntilHeight, t.Fee
		for _, x := range t.Recipients {
			add(x.RecipientAddress, x.Amount)
		}
	case *api.GenesisWithdrawal:
		r.Timestamp, r.Until, r.Issuance = t.Timestamp, t.ValidUntilHeight, t.GenesisTransactionHash
		add(t.RecipientAddress, t.Amount)
	case *api.FeePayment:
		add(t.RecipientAddress, t.Amount)
	case *api.BlockSubsidy:
		add(t.RecipientAddress, t.Amount)
	case *api.StakeDeposit:
		r.Source, _ = api.Encode(api.AddressOf(t.SenderPublicKey))
		r.Fee = t.Fee
		r.Debit, err = t.Amount.Add(t.Fee)
		return r, err
	default:
		return Record{}, ErrInvalid
	}
	// Only transactions with a source reduce the balance of an address.
	if r.Source != "" {
		r.Internal = r.internal(s.owns)
		r.Debit = r.Fee
		for _, p := range r.Payments {
			r.Debit, err = r.Debit.Add(p.Amount)
			if err != nil {
				return Record{}, err
			}
		}
	}
	return r, nil
}

// tip returns the active tip after checking the network and its consistency.
func (w *Wallet) tip() (Tip, error) {
	if w.closed || w.backend == nil {
		return Tip{}, ErrBackend
	}
	return readTip(w.backend, w.s.Info.Network)
}

// readTip returns the tip of a backend after the same checks.
func readTip(b Backend, network Network) (Tip, error) {
	t, err := b.Tip()
	if err != nil {
		return Tip{}, err
	}
	if t.Network != network {
		return Tip{}, ErrNetwork
	}
	if t.Hash == [64]byte{} || t.Height == ^uint64(0) || (t.Height == 0 && t.Hash != t.Network.Genesis) {
		return Tip{}, ErrBackend
	}
	return t, nil
}

// stable returns ErrBackend if the tip is no longer t.
func (w *Wallet) stable(t Tip) error {
	now, err := w.tip()
	if err != nil {
		return err
	}
	if now != t {
		return ErrBackend
	}
	return nil
}

// chain is the state of the node that one query reads. Without snapshots, the
// tip can move, and stable detects it.
type chain struct {
	Backend
	tip Tip
	fixed bool
}

// open prepares the reads of a query that holds no mutex.
func (w *Wallet) open(network Network) (chain, error) {
	// A closed wallet has no network.
	if w.backend == nil || network == (Network{}) {
		return chain{}, ErrBackend
	}
	c := chain{Backend: w.backend}
	if b, ok := w.backend.(api.SnapshotBackend); ok {
		snapshot, err := b.Snapshot()
		if err != nil {
			return chain{}, err
		}
		c.Backend, c.fixed = snapshot, true
	}
	var err error
	c.tip, err = readTip(c.Backend, network)
	return c, err
}

// stable returns ErrBackend if the reads may belong to more than one tip.
func (c chain) stable() error {
	if c.fixed {
		return nil
	}
	now, err := readTip(c.Backend, c.tip.Network)
	if err != nil {
		return err
	}
	if now != c.tip {
		return ErrBackend
	}
	return nil
}

// Sync preserves previously indexed movements if the node prunes their bodies.
func (w *Wallet) Sync() error {
	return w.SyncContext(context.Background())
}

// lockContext makes cancellation effective while waiting for another wallet
// operation. The existing non-context APIs retain their blocking behavior.
func lockContext(ctx context.Context, mu *sync.Mutex) error {
	if ctx.Done() == nil {
		mu.Lock()
		return nil
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if mu.TryLock() {
			if err := ctx.Err(); err != nil {
				mu.Unlock()
				return err
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// heightInterval separates two writes that only change the stored height.
const heightInterval = 5 * time.Minute

// observation is what a scan has read from the node. It does not modify the
// stored state, which can change during the scan.
type observation struct {
	tip Tip
	// orphaned holds the confirmed records whose block left the active chain.
	orphaned map[ID][64]byte
	// movements holds the confirmed transactions and pending the relevant ones
	// of the mempool. Both contain complete records.
	movements, pending []Record
	// scanned holds the addresses that were read.
	scanned map[string]bool
	// earliest is the first height with available blocks. With complete, the
	// scan covered the whole life of the wallet.
	earliest uint64
	complete bool
}

// interrupted returns an error if a scan must stop.
func (w *Wallet) interrupted(ctx context.Context) error {
	if w.closing.Load() {
		return ErrBackend
	}
	return ctx.Err()
}

// SyncContext stops scanning on cancellation before publishing the cache. The
// scan delays no other operation. What they change meanwhile is kept, and an
// address created meanwhile is read by the next scan.
func (w *Wallet) SyncContext(ctx context.Context) error {
	if err := lockContext(ctx, &w.syncMu); err != nil {
		return err
	}
	defer w.syncMu.Unlock()
	base := w.view()
	syncing := w.scan("[wallet] Synchronizing the history")
	o, err := w.observe(ctx, base.state, syncing)
	if errors.Is(err, api.ErrChanged) {
		return errors.Join(ErrBackend, err)
	}
	if err != nil {
		return err
	}
	if err := lockContext(ctx, &w.mu); err != nil {
		return err
	}
	defer w.mu.Unlock()
	if w.closed {
		return ErrBackend
	}
	s := w.s.apply(o)
	syncing.finish("[wallet] History synchronized", "height", o.tip.Height, "address_count", len(o.scanned), "movements", len(o.movements), "records", len(s.Records))
	unchanged := s.Info == w.s.Info && slices.EqualFunc(s.Records, w.s.Records, Record.equal)
	if unchanged && !w.unsynced {
		if s.Height == w.s.Height && s.Hash == w.s.Hash {
			w.scanned = o.scanned
			return nil
		}
		// The next scan finds the height again, so losing it costs little.
		if !w.heightSaved.IsZero() && time.Since(w.heightSaved) < heightInterval {
			w.s, w.unsaved, w.scanned = s, true, o.scanned
			w.publish()
			return nil
		}
	}
	before := w.s.Records
	err = w.commit(s, w.header, w.key, false, maxHistoryFile)
	if err == nil || errors.Is(err, ErrUncertain) {
		w.scanned = o.scanned
		w.logStatusChanges(before, s.Records)
	}
	return err
}

// observe reads the chain and the mempool without holding mu. The caller holds
// syncMu.
func (w *Wallet) observe(ctx context.Context, base state, syncing *scan) (observation, error) {
	c, err := w.open(base.Info.Network)
	if err != nil {
		return observation{}, err
	}
	t := c.tip
	o := observation{tip: t, orphaned: make(map[ID][64]byte), scanned: make(map[string]bool), complete: true}
	addresses := uint64(len(base.Entries))
	w.log().Debug("[wallet] History synchronization started", "address_count", addresses, "records", len(base.Records), "from_height", base.Height, "height", t.Height)
	// While the last synchronized block is active, so are the earlier ones, and
	// their movements are already stored.
	extends := false
	if base.Hash != [64]byte{} && base.Height <= t.Height {
		hash, err := c.ActiveHash(base.Height)
		if err != nil {
			return observation{}, err
		}
		extends = hash == base.Hash
	}
	known := make(map[ID]bool, len(base.Records))
	for _, r := range base.Records {
		if err := w.interrupted(ctx); err != nil {
			return observation{}, err
		}
		known[r.ID] = true
		if r.Status != StatusConfirmed || extends && r.Height <= base.Height {
			continue
		}
		var hash [64]byte
		if r.Height <= t.Height {
			if hash, err = c.ActiveHash(r.Height); err != nil {
				return observation{}, err
			}
		}
		if hash != r.Block {
			o.orphaned[r.ID] = r.Block
		}
	}
	// Then read the confirmed movements of every address.
	ranged, _ := c.Backend.(api.RangeBackend)
	positions := make(map[ID]int)
	for done, e := range base.Entries {
		syncing.step(uint64(done), addresses)
		if err := w.interrupted(ctx); err != nil {
			return observation{}, err
		}
		a, err := api.Decode(e.Address)
		if err != nil {
			return observation{}, err
		}
		visit := func(m Movement) error {
			if err := w.interrupted(ctx); err != nil {
				return err
			}
			syncing.step(uint64(done), addresses)
			if m.Height > t.Height || m.Block == [64]byte{} {
				return ErrBackend
			}
			i, exists := positions[m.ID]
			if !exists {
				r := Record{ID: m.ID}
				if !known[m.ID] {
					var err error
					if r, err = describe(base, m.ID, m.Raw); err != nil {
						return err
					}
				}
				i = len(o.movements)
				positions[m.ID] = i
				o.movements = append(o.movements, r)
			}
			r := &o.movements[i]
			r.Status, r.Height, r.Block = StatusConfirmed, m.Height, m.Block
			return nil
		}
		if ranged != nil && extends && w.scanned[e.Address] {
			o.complete = false
			err = ranged.MovementsFrom(a, base.Height+1, visit)
		} else {
			err = c.Movements(a, visit)
		}
		if err != nil {
			return observation{}, err
		}
		o.scanned[e.Address] = true
	}
	if pool, ok := c.Backend.(PendingBackend); ok {
		if o.pending, err = w.observePool(ctx, base, pool); err != nil {
			return observation{}, err
		}
	}
	if o.earliest, err = earliestHeight(c.Backend); err != nil {
		return observation{}, err
	}
	if err := c.stable(); err != nil {
		return observation{}, err
	}
	return o, w.interrupted(ctx)
}

// earliestHeight returns the first height with available blocks, or zero if the
// backend does not report it.
func earliestHeight(b Backend) (uint64, error) {
	if history, ok := b.(api.HistoryBackend); ok {
		return history.EarliestHeight()
	}
	return 0, nil
}

// apply updates the current state with what a scan has read. It keeps the
// records and the addresses created during the scan.
func (s state) apply(o observation) state {
	t := o.tip
	// The blocks after the last one that the wallet has seen must still be
	// available. Only a complete scan can recover from a gap.
	if o.earliest > max(s.Height, s.Info.CreationHeight)+1 {
		s.Info.HistoryIncomplete = true
	} else if o.complete && o.earliest <= s.Info.CreationHeight+1 {
		s.Info.HistoryIncomplete = false
	}
	s.Height, s.Hash = t.Height, t.Hash
	s.Records = slices.Clone(s.Records)
	positions := make(map[ID]int, len(s.Records))
	// First, forget what the node no longer confirms.
	for i, r := range s.Records {
		positions[r.ID] = i
		if !r.Local {
			r.Raw = nil
			if r.Status == StatusPending {
				r.Status = StatusOrphaned
			}
		}
		if block, ok := o.orphaned[r.ID]; ok && r.Status == StatusConfirmed && r.Block == block {
			r.Status, r.Height, r.Block = StatusOrphaned, 0, [64]byte{}
		}
		s.Records[i] = r
	}
	for _, m := range o.movements {
		i, exists := positions[m.ID]
		if !exists {
			i = len(s.Records)
			positions[m.ID] = i
			s.Records = append(s.Records, m)
		}
		r := &s.Records[i]
		r.Status, r.Height, r.Block = StatusConfirmed, m.Height, m.Block
	}
	s.addPending(o.pending, positions)
	// Finally, resolve the unconfirmed records against the confirmed ones.
	confirmed := make(map[ID]bool)
	recent := make(map[string][]Record)
	for _, r := range s.Records {
		if r.Status == StatusConfirmed {
			confirmed[r.Group] = true
			if r.Source != "" && r.Until > t.Height {
				recent[r.Source] = append(recent[r.Source], r)
			}
		}
	}
	// The node requires increasing timestamps only until the later payment
	// expires. A payment that outlives it could still be confirmed then.
	superseded := func(r Record) bool {
		return slices.ContainsFunc(recent[r.Source], func(x Record) bool {
			return x.Timestamp >= r.Timestamp && x.Until >= r.Until
		})
	}
	for i := range s.Records {
		r := &s.Records[i]
		if (!r.Local && r.Status != StatusPending) || r.Status == StatusConfirmed {
			continue
		}
		switch {
		case confirmed[r.Group]:
			r.Status = StatusReplaced
		case t.Height >= r.Until:
			r.Status = StatusExpired
		case superseded(*r):
			r.Status = StatusReplaced
		case r.Status == StatusExpired || r.Status == StatusReplaced:
			r.Status = StatusOrphaned
		}
	}
	owned := s.addresses()
	owns := func(address string) bool { return owned[address] }
	// Anyone can fill the mempool with payments to this wallet. Keep those of
	// other senders only while they are pending or confirmed.
	s.Records = slices.DeleteFunc(s.Records, func(r Record) bool {
		return !r.Local && r.Status != StatusConfirmed && r.Status != StatusPending && !owns(r.Source)
	})
	for i, r := range s.Records {
		s.Records[i].Internal = r.internal(owns)
	}
	return s
}

// History returns one page of the stored records, unconfirmed first.
func (w *Wallet) History(offset, limit int) []Record {
	_, rows := w.CachedHistory(offset, limit)
	return rows
}

// CachedHistory returns the stored height and records in one read. It does
// not contact the backend; height zero can also mean never synchronized.
func (w *Wallet) CachedHistory(offset, limit int) (uint64, []Record) {
	v := w.view()
	return v.Height, v.page(v.order(), offset, limit)
}

// HistoryStatus describes the stored history. Current means that it belongs to
// the active tip of the node, and Complete that no block was missing. Hash is
// zero if the wallet was never synchronized.
type HistoryStatus struct {
	Height uint64
	Hash [64]byte
	Current, Complete, DiscoveryPending bool
}

// HistoryStatus compares the stored history with the active tip.
func (w *Wallet) HistoryStatus() HistoryStatus { return w.status(w.view()) }

// HistoryPage returns a page of History, or of PendingHistory, together with the
// status that it belongs to.
func (w *Wallet) HistoryPage(pending bool, offset, limit int) (HistoryStatus, []Record) {
	v := w.view()
	rows := v.order()
	if pending {
		rows = v.unresolved()
	}
	return w.status(v), v.page(rows, offset, limit)
}

// Record returns a copy of a stored record.
func (w *Wallet) Record(id ID) (Record, bool) {
	for _, r := range w.view().Records {
		if r.ID == id {
			return r.clone(), true
		}
	}
	return Record{}, false
}

// status describes the history of a view.
func (w *Wallet) status(v *view) HistoryStatus {
	h := HistoryStatus{Height: v.Height, Hash: v.Hash, Complete: !v.Info.HistoryIncomplete, DiscoveryPending: v.Info.DiscoveryPending}
	if w.backend != nil {
		t, err := readTip(w.backend, v.Info.Network)
		h.Current = err == nil && t.Height == v.Height && t.Hash == v.Hash
	}
	return h
}

// PendingHistory lists observed pending transactions and unresolved local plans.
func (w *Wallet) PendingHistory(offset, limit int) []Record {
	v := w.view()
	return v.page(v.unresolved(), offset, limit)
}

// unresolved returns the sorted records of PendingHistory.
func (v *view) unresolved() []Record {
	var rows []Record
	for _, r := range v.order() {
		if r.Status == StatusPending || r.Local && (r.Status == StatusPrepared || r.Status == StatusSigned || r.Status == StatusRejected || r.Status == StatusOrphaned) {
			rows = append(rows, r)
		}
	}
	return rows
}

// historyOrder returns the records with the unconfirmed ones first and then the
// newest heights.
func historyOrder(records []Record) []Record {
	rows := slices.Clone(records)
	// Later records go first when the heights are equal.
	slices.Reverse(rows)
	slices.SortStableFunc(rows, func(a, b Record) int {
		if a.Height == 0 && b.Height != 0 {
			return -1
		}
		if b.Height == 0 && a.Height != 0 {
			return 1
		}
		return cmp.Compare(b.Height, a.Height)
	})
	return rows
}

// page returns copies of one page of sorted records.
func (v *view) page(rows []Record, offset, limit int) []Record {
	if offset < 0 || offset >= len(rows) || limit <= 0 {
		return nil
	}
	rows = slices.Clone(rows[offset:offset+min(limit, len(rows)-offset)])
	for i, r := range rows {
		rows[i] = r.clone()
		if r.Status == StatusConfirmed {
			rows[i].Confirmations = v.Height - r.Height + 1
		}
	}
	return rows
}

// PendingIncoming can include payments without funds. It stops at the maximum
// Amount instead of failing.
type Balance struct {
	Total, Available, Locked, Immature Amount
	PendingIncoming, PendingOutgoing, Spendable Amount
}

// saturate returns the maximum Amount if n does not fit.
func saturate(n *big.Int) Amount {
	a, err := api.FromUnits(n)
	if err != nil {
		for i := range a { a[i] = 0xff }
	}
	return a
}

// active returns one record for each group that still reserves funds.
func (s state) active() map[ID]Record {
	groups, _ := s.activeContext(context.Background())
	return groups
}

// activeContext selects the most expensive version of each payment that could
// still be confirmed.
func (s state) activeContext(ctx context.Context) (map[ID]Record, error) {
	groups := make(map[ID]Record)
	for _, r := range s.Records {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if (!r.Local && r.Status != StatusPending) || r.Status == StatusConfirmed || r.Status == StatusExpired || r.Status == StatusReplaced || r.Status == StatusPrepared {
			continue
		}
		if old, ok := groups[r.Group]; !ok || r.Debit.Cmp(old.Debit) > 0 {
			groups[r.Group] = r
		}
	}
	return groups, nil
}

// balance calculates the balance of one address.
func (w *Wallet) balance(address string, account Account) (Balance, error) {
	return balance(w.s.active(), address, account, nil)
}

// balance combines the confirmed amounts with the active reservations. The
// payments from the addresses of ignored are not counted as incoming.
func balance(active map[ID]Record, address string, account Account, ignored map[string]bool) (Balance, error) {
	b := Balance{Available: account.Available, Locked: account.Locked, Immature: account.Immature}
	var err error
	b.Total, err = b.Available.Add(b.Locked)
	if err != nil {
		return Balance{}, err
	}
	b.Total, err = b.Total.Add(b.Immature)
	if err != nil {
		return Balance{}, err
	}
	out, in := new(big.Int), new(big.Int)
	for _, r := range active {
		if r.Source == address {
			out.Add(out, r.Debit.Units())
		}
		if ignored[r.Source] { continue }
		for _, p := range r.Payments {
			if p.Address == address {
				in.Add(in, p.Amount.Units())
			}
		}
	}
	b.PendingOutgoing, err = api.FromUnits(out)
	if err != nil {
		return Balance{}, err
	}
	b.PendingIncoming = saturate(in)
	// Spendable stays at zero if the reservations exceed the available
	// balance.
	if b.Available.Cmp(b.PendingOutgoing) >= 0 {
		b.Spendable, err = b.Available.Sub(b.PendingOutgoing)
	}
	return b, err
}

// funds returns the amount that the node accepts for the next block. A backend
// that does not report it leaves the available balance as the limit.
func funds(account Account) Amount {
	if account.NextBlock.Cmp(account.Available) > 0 {
		return account.NextBlock
	}
	return account.Available
}

// usable subtracts the outgoing reservations. It can exceed Spendable, which
// only counts the balance already available.
func (b Balance) usable(account Account) Amount {
	left, err := funds(account).Sub(b.PendingOutgoing)
	if err != nil {
		return Amount{}
	}
	return left
}

// Balance accepts an empty address for the entire wallet, including archived entries.
func (w *Wallet) Balance(address string) (Balance, error) {
	return w.BalanceContext(context.Background(), address)
}

// BalanceContext reads the same snapshot while honoring cancellation.
func (w *Wallet) BalanceContext(ctx context.Context, address string) (Balance, error) {
	b, _, err := w.BalanceAt(ctx, address)
	return b, err
}

// BalanceAt also returns the tip of the amounts. Total, Available, Locked and
// Immature are exact at that tip, even if the history was never synchronized.
// The other ones depend on the stored history; see HistoryStatus.
//
// A payment between two owned addresses is not new money, so it does not count
// as incoming in the balance of the entire wallet.
func (w *Wallet) BalanceAt(ctx context.Context, address string) (Balance, Tip, error) {
	if err := ctx.Err(); err != nil { return Balance{}, Tip{}, err }
	v := w.view()
	c, err := w.open(v.Info.Network)
	if err != nil {
		return Balance{}, Tip{}, err
	}
	var own map[string]bool
	if address == "" {
		own = v.owned()
	} else if !v.owned()[address] {
		return Balance{}, Tip{}, ErrAddress
	}
	active, err := v.activeContext(ctx)
	if err != nil {
		return Balance{}, Tip{}, err
	}
	var total Balance
	for _, e := range v.Entries {
		if err := ctx.Err(); err != nil { return Balance{}, Tip{}, err }
		if address != "" && address != e.Address {
			continue
		}
		a, err := api.Decode(e.Address)
		if err != nil {
			return Balance{}, Tip{}, err
		}
		account, err := c.Account(a)
		if err != nil {
			return Balance{}, Tip{}, err
		}
		b, err := balance(active, e.Address, account, own)
		if err != nil {
			return Balance{}, Tip{}, err
		}
		dst := []*Amount{&total.Total, &total.Available, &total.Locked, &total.Immature, &total.PendingOutgoing, &total.Spendable}
		for i, x := range []Amount{b.Total, b.Available, b.Locked, b.Immature, b.PendingOutgoing, b.Spendable} {
			*dst[i], err = dst[i].Add(x)
			if err != nil {
				return Balance{}, Tip{}, err
			}
		}
		total.PendingIncoming = saturate(new(big.Int).Add(total.PendingIncoming.Units(), b.PendingIncoming.Units()))
	}
	if err := c.stable(); err != nil { return Balance{}, Tip{}, err }
	// The last backend call cannot be interrupted.
	if err := ctx.Err(); err != nil { return Balance{}, Tip{}, err }
	return total, c.tip, nil
}

// errUsed stops the scan of an address after its first movement.
var errUsed = errors.New("address used")

// Discover scans at least through the requested index (inclusive) before applying the gap.
// Empty trailing probes are not persisted. An incomplete index can miss spent addresses.
func (w *Wallet) Discover(throughIndex, gap uint64) error {
	return w.DiscoverContext(context.Background(), throughIndex, gap)
}

// DiscoverContext checks for cancellation before each address and stores
// nothing if it stops early. The search ends a pending discovery only if the
// node was synchronized from beginning to end.
func (w *Wallet) DiscoverContext(ctx context.Context, throughIndex, gap uint64) error {
	if err := lockContext(ctx, &w.syncMu); err != nil {
		return err
	}
	defer w.syncMu.Unlock()
	if w.current() != Unlocked {
		return ErrLocked
	}
	if gap == 0 { gap = DefaultAddressGapLimit }
	final := w.synchronized == nil || w.synchronized()
	v := w.view()
	c, err := w.open(v.Info.Network)
	if err != nil {
		return err
	}
	entries := slices.Clone(v.Entries)
	// Always keep the known addresses and the requested range.
	keep := max(uint64(len(entries)), throughIndex+1)
	if throughIndex == ^uint64(0) {
		return ErrInvalid
	}
	var empty uint64
	discovering := w.scan("[wallet] Discovering addresses")
	for i := uint64(0); i < keep || empty < gap; i++ {
		// Each used address moves the end of the scan.
		discovering.step(i, keep+gap)
		if err := w.interrupted(ctx); err != nil {
			return err
		}
		if w.current() != Unlocked {
			return ErrLocked
		}
		if i >= uint64(len(entries)) {
			e, err := w.entry(i)
			if err != nil {
				return err
			}
			entries = append(entries, e)
		}
		a, err := api.Decode(entries[i].Address)
		if err != nil {
			return err
		}
		x, err := c.Account(a)
		if err != nil {
			return err
		}
		// An address without balances can still have an earlier history.
		used := x != (Account{})
		if !used {
			// One movement is enough.
			err = c.Movements(a, func(Movement) error { used = true; return errUsed })
			if err != nil && !errors.Is(err, errUsed) {
				return err
			}
		}
		if used || i < keep {
			keep = max(keep, i+1)
			empty = 0
		} else {
			empty++
		}
	}
	discovering.finish("[wallet] Address discovery completed", "scanned", len(entries), "address_count", keep)
	earliest, err := earliestHeight(c.Backend)
	if err != nil {
		return err
	}
	if err := c.stable(); err != nil {
		return err
	}
	final = final && (w.synchronized == nil || w.synchronized())
	if err := lockContext(ctx, &w.mu); err != nil {
		return err
	}
	defer w.mu.Unlock()
	// The addresses created during the search are the same ones. Discard the
	// unused addresses at the end of the search.
	s := w.s
	if n := uint64(len(s.Entries)); keep > n {
		s.Entries = append(slices.Clone(s.Entries), entries[n:keep]...)
		// The new addresses may have movements in blocks that were pruned.
		if earliest > s.Info.CreationHeight+1 { s.Info.HistoryIncomplete = true }
	}
	s.Info.NextAddressIndex = uint64(len(s.Entries))
	if final { s.Info.DiscoveryPending = false }
	return w.save(s)
}
