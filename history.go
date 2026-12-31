package wallet

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"math/big"
	"reflect"
	"slices"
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
// source.
type Record struct {
	ID, Group ID
	Status TransactionStatus
	Type uint8
	Source string
	Payments []Payment
	Fee, Debit Amount
	Timestamp, Until, Height, Confirmations uint64
	Block [64]byte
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
		r.Timestamp, r.Until = t.Timestamp, t.ValidUntilHeight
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
	t, err := w.backend.Tip()
	if err != nil {
		return Tip{}, err
	}
	if t.Network != w.s.Info.Network {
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

// Sync preserves previously indexed movements if the node prunes their bodies.
func (w *Wallet) Sync() error {
	return w.SyncContext(context.Background())
}

// lockContext makes cancellation effective while waiting for another wallet
// operation. The existing non-context APIs retain their blocking behavior.
func (w *Wallet) lockContext(ctx context.Context) error {
	if ctx.Done() == nil {
		w.mu.Lock()
		return nil
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.mu.TryLock() {
			if err := ctx.Err(); err != nil {
				w.mu.Unlock()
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

// SyncContext stops scanning on cancellation before publishing the cache.
func (w *Wallet) SyncContext(ctx context.Context) error {
	if err := w.lockContext(ctx); err != nil {
		return err
	}
	defer w.mu.Unlock()
	t, err := w.tip()
	if err != nil {
		return err
	}
	s := w.s
	s.Height = t.Height
	s.Records = slices.Clone(s.Records)
	syncing, addresses, movements := w.scan("[wallet] Synchronizing the history"), uint64(len(s.Entries)), 0
	w.log().Debug("[wallet] History synchronization started", "address_count", addresses, "records", len(s.Records), "from_height", w.s.Height, "height", t.Height)
	positions := make(map[ID]int)
	// First, check that the confirmed records are still on the active chain.
	for i, r := range s.Records {
		if err := ctx.Err(); err != nil {
			return err
		}
		positions[r.ID] = i
		if !r.Local {
			r.Raw = nil
			if r.Status == StatusPending {
				r.Status = StatusOrphaned
			}
			s.Records[i] = r
		}
		if r.Status != StatusConfirmed {
			continue
		}
		var hash [64]byte
		if r.Height <= t.Height {
			hash, err = w.backend.ActiveHash(r.Height)
			if err != nil {
				return err
			}
		}
		if hash != r.Block {
			r.Status, r.Height, r.Block = StatusOrphaned, 0, [64]byte{}
			s.Records[i] = r
		}
	}
	// Then read the confirmed movements of every address.
	for done, e := range s.Entries {
		syncing.step(uint64(done), addresses)
		if err := ctx.Err(); err != nil {
			return err
		}
		a, err := api.Decode(e.Address)
		if err != nil {
			return err
		}
		err = w.backend.Movements(a, func(m Movement) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			movements++
			syncing.step(uint64(done), addresses)
			if m.Height > t.Height || m.Block == [64]byte{} {
				return ErrBackend
			}
			i, exists := positions[m.ID]
			if !exists {
				r, err := describe(s, m.ID, m.Raw)
				if err != nil {
					return err
				}
				i = len(s.Records)
				positions[m.ID] = i
				s.Records = append(s.Records, r)
			}
			r := &s.Records[i]
			r.Status, r.Height, r.Block = StatusConfirmed, m.Height, m.Block
			return nil
		})
		if err != nil {
			return err
		}
	}
	if pool, ok := w.backend.(PendingBackend); ok {
		if err := s.pending(ctx, pool, positions); err != nil {
			return err
		}
	}
	// Finally, resolve the unconfirmed records against the confirmed ones.
	confirmed := make(map[ID]bool)
	recent := make(map[string][]Record)
	for _, r := range s.Records {
		if err := ctx.Err(); err != nil {
			return err
		}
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
		if err := ctx.Err(); err != nil {
			return err
		}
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
	owned := make(map[string]bool)
	for _, e := range s.Entries {
		owned[e.Address] = true
	}
	owns := func(address string) bool { return owned[address] }
	// Anyone can fill the mempool with payments to this wallet. Keep those of
	// other senders only while they are pending or confirmed.
	s.Records = slices.DeleteFunc(s.Records, func(r Record) bool {
		return !r.Local && r.Status != StatusConfirmed && r.Status != StatusPending && !owns(r.Source)
	})
	for i, r := range s.Records {
		s.Records[i].Internal = r.internal(owns)
	}
	if err = w.stable(t); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	syncing.finish("[wallet] History synchronized", "height", t.Height, "address_count", addresses, "movements", movements, "records", len(s.Records))
	// Do not write the file if nothing changed.
	same := func(a, b Record) bool { return reflect.DeepEqual(a, b) }
	if !w.unsynced && s.Height == w.s.Height && slices.EqualFunc(s.Records, w.s.Records, same) {
		return nil
	}
	return w.commit(s, w.header, w.key, false, maxHistoryFile)
}

// History returns one page of the stored records, unconfirmed first.
func (w *Wallet) History(offset, limit int) []Record {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.historyPage(slices.Clone(w.s.Records), offset, limit)
}

// CachedHistory returns the stored height and records in one read. It does
// not contact the backend; height zero can also mean never synchronized.
func (w *Wallet) CachedHistory(offset, limit int) (uint64, []Record) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.s.Height, w.historyPage(slices.Clone(w.s.Records), offset, limit)
}

// PendingHistory lists observed pending transactions and unresolved local plans.
func (w *Wallet) PendingHistory(offset, limit int) []Record {
	w.mu.Lock()
	defer w.mu.Unlock()
	var rows []Record
	for _, r := range w.s.Records {
		if r.Status == StatusPending || r.Local && (r.Status == StatusPrepared || r.Status == StatusSigned || r.Status == StatusRejected || r.Status == StatusOrphaned) {
			rows = append(rows, r)
		}
	}
	return w.historyPage(rows, offset, limit)
}

// historyPage sorts the records and returns copies of one page.
func (w *Wallet) historyPage(rows []Record, offset, limit int) []Record {
	if offset < 0 || offset >= len(rows) || limit <= 0 {
		return nil
	}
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
	rows = rows[offset:offset+min(limit, len(rows)-offset)]
	for i, r := range rows {
		rows[i] = r.clone()
		if r.Status == StatusConfirmed {
			rows[i].Confirmations = w.s.Height - r.Height + 1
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
	return w.balanceContext(context.Background(), address, account)
}

// balanceContext combines the confirmed amounts with the active reservations.
func (w *Wallet) balanceContext(ctx context.Context, address string, account Account) (Balance, error) {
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
	active, err := w.s.activeContext(ctx)
	if err != nil {
		return Balance{}, err
	}
	for _, r := range active {
		if err := ctx.Err(); err != nil { return Balance{}, err }
		if r.Source == address {
			out.Add(out, r.Debit.Units())
		}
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
	if err := w.lockContext(ctx); err != nil { return Balance{}, err }
	defer w.mu.Unlock()
	t, err := w.tip()
	if err != nil {
		return Balance{}, err
	}
	if address != "" && !w.s.owns(address) {
		return Balance{}, ErrInvalid
	}
	var total Balance
	for _, e := range w.s.Entries {
		if err := ctx.Err(); err != nil { return Balance{}, err }
		if address != "" && address != e.Address {
			continue
		}
		a, err := api.Decode(e.Address)
		if err != nil {
			return Balance{}, err
		}
		account, err := w.backend.Account(a)
		if err != nil {
			return Balance{}, err
		}
		b, err := w.balanceContext(ctx, e.Address, account)
		if err != nil {
			return Balance{}, err
		}
		dst := []*Amount{&total.Total, &total.Available, &total.Locked, &total.Immature, &total.PendingOutgoing, &total.Spendable}
		for i, x := range []Amount{b.Total, b.Available, b.Locked, b.Immature, b.PendingOutgoing, b.Spendable} {
			*dst[i], err = dst[i].Add(x)
			if err != nil {
				return Balance{}, err
			}
		}
		total.PendingIncoming = saturate(new(big.Int).Add(total.PendingIncoming.Units(), b.PendingIncoming.Units()))
	}
	if err := w.stable(t); err != nil { return Balance{}, err }
	// The last backend call cannot be interrupted.
	if err := ctx.Err(); err != nil { return Balance{}, err }
	return total, nil
}

// errUsed stops the scan of an address after its first movement.
var errUsed = errors.New("address used")

// Discover scans at least through the requested index (inclusive) before applying the gap.
// Empty trailing probes are not persisted. An incomplete index can miss spent addresses.
func (w *Wallet) Discover(throughIndex, gap uint64) error {
	return w.DiscoverContext(context.Background(), throughIndex, gap)
}

// DiscoverContext checks for cancellation before each address and stores
// nothing if it stops early.
func (w *Wallet) DiscoverContext(ctx context.Context, throughIndex, gap uint64) error {
	if err := w.lockContext(ctx); err != nil {
		return err
	}
	defer w.mu.Unlock()
	if w.current() != Unlocked {
		return ErrLocked
	}
	if gap == 0 { gap = DefaultAddressGapLimit }
	t, err := w.tip()
	if err != nil {
		return err
	}
	s := w.s
	s.Entries = slices.Clone(s.Entries)
	// Always keep the known addresses and the requested range.
	keep := max(uint64(len(s.Entries)), throughIndex+1)
	if throughIndex == ^uint64(0) {
		return ErrInvalid
	}
	var empty uint64
	discovering := w.scan("[wallet] Discovering addresses")
	for i := uint64(0); i < keep || empty < gap; i++ {
		// Each used address moves the end of the scan.
		discovering.step(i, keep+gap)
		if err := ctx.Err(); err != nil {
			return err
		}
		if w.current() != Unlocked {
			return ErrLocked
		}
		if i >= uint64(len(s.Entries)) {
			e, err := w.entry(i)
			if err != nil {
				return err
			}
			s.Entries = append(s.Entries, e)
		}
		a, err := api.Decode(s.Entries[i].Address)
		if err != nil {
			return err
		}
		x, err := w.backend.Account(a)
		if err != nil {
			return err
		}
		// An address without balances can still have an earlier history.
		used := x != (Account{})
		if !used {
			// One movement is enough.
			err = w.backend.Movements(a, func(Movement) error { used = true; return errUsed })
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
	discovering.finish("[wallet] Address discovery completed", "scanned", len(s.Entries), "address_count", keep)
	// Discard the unused addresses at the end of the scan.
	s.Entries = s.Entries[:keep]
	s.Info.NextAddressIndex = keep
	if err := w.stable(t); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return w.save(s)
}
