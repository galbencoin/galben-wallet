package wallet

import (
	"bytes"
	"errors"
	"math/big"
	"slices"
	"time"

	api "galben.org/node/walletapi"
)

// Request.Fee applies separately to every transaction in the result.
type Request struct {
	Source string
	Payments []Payment
	Fee Amount
	ValidUntilHeight uint64
}

// Plan has no public setters. Review every part before signing.
type Plan struct {
	owner [16]byte
	tip Tip
	parts []Record
}

// Parts returns copies of the transactions in the plan.
func (p Plan) Parts() []Record {
	out := make([]Record, len(p.parts))
	for i, r := range p.parts { out[i] = r.clone() }
	return out
}

// TotalFee adds the fees of all the parts.
func (p Plan) TotalFee() (Amount, error) {
	n := new(big.Int)
	for _, r := range p.parts { n.Add(n, r.Fee.Units()) }
	return api.FromUnits(n)
}

// candidate is an address with enough funds for a fee, and the amount left
// after paying it.
type candidate struct {
	address string
	capacity Amount
}

// latest returns the last timestamp used by an address in the stored records.
func (s state) latest(source string, withdrawal bool) uint64 {
	var ts uint64
	for _, r := range s.Records {
		if withdrawal {
			if r.Source == "" && len(r.Payments) == 1 && r.Payments[0].Address == source {
				ts = max(ts, r.Timestamp)
			}
		} else if r.Source == source {
			ts = max(ts, r.Timestamp)
		}
	}
	return ts
}

// payment builds one unsigned payment from a source address.
func (w *Wallet) payment(source string, ts, until uint64, payments []Payment, fee Amount) (Record, error) {
	if w.current() != Unlocked {
		return Record{}, ErrLocked
	}
	sk, err := w.signer(source)
	if err != nil {
		return Record{}, err
	}
	rs := make([]api.Recipient, len(payments))
	for i, p := range payments {
		a, err := api.Decode(p.Address)
		if err != nil {
			return Record{}, err
		}
		rs[i] = api.Recipient{RecipientAddress: a, Amount: p.Amount}
	}
	tx, err := api.Payment(ts, until, sk.PublicKey(), rs, fee)
	if err != nil {
		return Record{}, err
	}
	return w.prepare(tx)
}

// prepare converts a transaction into a local record.
func (w *Wallet) prepare(tx api.Transaction) (Record, error) {
	ctx := api.Context{ChainID: w.s.Info.Network.ChainID}
	id, err := ctx.Hash(tx)
	if err != nil {
		return Record{}, err
	}
	raw, err := api.Marshal(tx)
	if err != nil {
		return Record{}, err
	}
	r, err := describe(w.s, id, raw)
	r.Status, r.Local, r.Raw = StatusPrepared, true, raw
	return r, err
}

// share returns how much of a payment one source can cover, or zero. Both the
// share and what is left for other sources must be valid payments.
func share(payment, capacity Amount) Amount {
	if payment.Cmp(capacity) <= 0 {
		return payment
	}
	minimum, err := api.FromUnits(big.NewInt(api.MinimumPayment))
	if err != nil {
		return Amount{}
	}
	limit, err := payment.Sub(minimum)
	if err != nil {
		return Amount{}
	}
	if limit.Cmp(capacity) < 0 { capacity = limit }
	if !api.ValidPayment(capacity) {
		return Amount{}
	}
	return capacity
}

// PrepareTransfer selects the sources of a payment and returns an unsigned
// plan. It uses one source if possible, and otherwise as many as needed.
func (w *Wallet) PrepareTransfer(req Request) (Plan, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current() != Unlocked {
		return Plan{}, ErrLocked
	}
	if len(req.Payments) == 0 || len(req.Payments) > api.MaxRecipients {
		return Plan{}, ErrInvalid
	}
	if !api.ValidFee(req.Fee) {
		return Plan{}, ErrFee
	}
	t, err := w.tip()
	if err != nil {
		return Plan{}, err
	}
	if err := api.CheckHeight(t.Height+1, req.ValidUntilHeight); err != nil {
		return Plan{}, err
	}
	ts := uint64(time.Now().Unix())
	seen := make(map[string]bool)
	total := new(big.Int)
	for _, p := range req.Payments {
		if _, err := DecodeAddress(p.Address); err != nil {
			return Plan{}, err
		}
		if seen[p.Address] {
			return Plan{}, ErrAddress
		}
		if !api.ValidPayment(p.Amount) {
			return Plan{}, ErrAmount
		}
		seen[p.Address] = true
		total.Add(total, p.Amount.Units())
	}
	if _, err := api.FromUnits(total); err != nil {
		return Plan{}, errors.Join(ErrAmount, err)
	}
	// Collect the addresses that can pay at least the fee.
	var list []candidate
	active := w.s.active()
	wait := false
	for _, e := range w.s.Entries {
		if seen[e.Address] || (req.Source == "" && e.Archived) || (req.Source != "" && e.Address != req.Source) {
			continue
		}
		a, err := api.Decode(e.Address)
		if err != nil {
			return Plan{}, err
		}
		x, err := w.backend.Account(a)
		if err != nil {
			return Plan{}, err
		}
		b, err := balance(active, e.Address, x, nil)
		if err != nil {
			return Plan{}, err
		}
		usable := b.usable(x)
		if usable.Cmp(req.Fee) <= 0 {
			continue
		}
		// The node requires increasing timestamps for each sender.
		if ts <= max(x.LastTransfer, w.s.latest(e.Address, false)) {
			wait = true
			continue
		}
		capacity, err := usable.Sub(req.Fee)
		if err != nil {
			return Plan{}, err
		}
		list = append(list, candidate{e.Address, capacity})
	}
	// Prefer the smallest source that covers the total. If there is none, use
	// the largest ones first.
	slices.SortStableFunc(list, func(a, b candidate) int { return b.capacity.Cmp(a.capacity) })
	for i := len(list)-1; i >= 0; i-- {
		if list[i].capacity.Units().Cmp(total) >= 0 {
			list = list[i:i+1]
			break
		}
	}
	plan := Plan{owner: w.s.Info.ID, tip: t}
	left := slices.Clone(req.Payments)
	// Assign the payments to the sources in order, splitting them when
	// needed.
	for _, c := range list {
		capacity := c.capacity
		var part []Payment
		for len(left) > 0 {
			take := Payment{left[0].Address, share(left[0].Amount, capacity)}
			if take.Amount == (Amount{}) { break }
			part = append(part, take)
			capacity, err = capacity.Sub(take.Amount)
			if err != nil {
				return Plan{}, err
			}
			left[0].Amount, err = left[0].Amount.Sub(take.Amount)
			if err != nil {
				return Plan{}, err
			}
			if left[0].Amount == (Amount{}) { left = left[1:] }
		}
		if len(part) == 0 { continue }
		r, err := w.payment(c.address, ts, req.ValidUntilHeight, part, req.Fee)
		if err != nil {
			return Plan{}, err
		}
		plan.parts = append(plan.parts, r)
		if len(left) == 0 {
			return plan, w.stable(t)
		}
	}
	// The funds may be enough once the addresses in use can sign again.
	if wait {
		return Plan{}, ErrTimestamp
	}
	return Plan{}, ErrFunds
}

// find returns the position of a record.
func (w *Wallet) find(id ID) (int, error) {
	for i, r := range w.s.Records {
		if r.ID == id {
			return i, nil
		}
	}
	return 0, ErrInvalid
}

// The mempool only replaces a payment if the fee rises by this percentage,
// rounded up, or reaches the maximum.
const replacementFeePercent = 10

// replaces reports whether the mempool would accept fee as a replacement.
func replaces(fee, old Amount) bool {
	n, m := old.Units().Uint64(), fee.Units().Uint64()
	if m <= n {
		return false
	}
	next, err := fee.Add(Amount{len(Amount{})-1: 1})
	return m >= n+(n*replacementFeePercent+99)/100 || err == nil && !api.ValidFee(next)
}

// PrepareFeeChange requires a fee that can replace every signed version.
func (w *Wallet) PrepareFeeChange(id ID, fee Amount) (Plan, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current() != Unlocked {
		return Plan{}, ErrLocked
	}
	t, err := w.tip()
	if err != nil {
		return Plan{}, err
	}
	i, err := w.find(id)
	if err != nil {
		return Plan{}, err
	}
	old := w.s.Records[i]
	if !old.Local || old.Source == "" {
		return Plan{}, ErrInvalid
	}
	if !api.ValidFee(fee) {
		return Plan{}, ErrFee
	}
	if _, ok := w.s.active()[old.Group]; !ok {
		return Plan{}, ErrConflict
	}
	// Any of the signed versions could be the one that the mempool holds.
	for _, r := range w.s.Records {
		if r.Group == old.Group && !replaces(fee, r.Fee) {
			return Plan{}, ErrFee
		}
	}
	if err := api.CheckHeight(t.Height+1, old.Until); err != nil {
		return Plan{}, err
	}
	a, err := api.Decode(old.Source)
	if err != nil {
		return Plan{}, err
	}
	x, err := w.backend.Account(a)
	if err != nil {
		return Plan{}, err
	}
	if old.Timestamp <= x.LastTransfer {
		return Plan{}, ErrConflict
	}
	r, err := w.payment(old.Source, old.Timestamp, old.Until, old.Payments, fee)
	if err != nil {
		return Plan{}, err
	}
	// The new version shares the group and the reservation of the original.
	r.Group = old.Group
	return Plan{w.s.Info.ID, t, []Record{r}}, nil
}

// SignTransfer commits all signed parts before returning any bytes.
func (w *Wallet) SignTransfer(plan Plan) ([]Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current() != Unlocked {
		return nil, ErrLocked
	}
	if len(plan.parts) == 0 || plan.owner != w.s.Info.ID {
		return nil, ErrInvalid
	}
	if err := w.stable(plan.tip); err != nil {
		return nil, err
	}
	ctx := api.Context{ChainID: w.s.Info.Network.ChainID}
	rows := plan.Parts()
	s := w.s
	s.Records = slices.Clone(s.Records)
	// Repeat every check, because time has passed since the plan was
	// prepared.
	for i, r := range rows {
		if _, err := w.find(r.ID); err == nil {
			return nil, ErrConflict
		}
		a, err := api.Decode(r.Source)
		if err != nil {
			return nil, err
		}
		x, err := w.backend.Account(a)
		if err != nil {
			return nil, err
		}
		if r.Timestamp <= x.LastTransfer || r.Timestamp > uint64(time.Now().Unix()) {
			return nil, ErrTimestamp
		}
		b, err := w.balance(r.Source, x)
		if err != nil {
			return nil, err
		}
		reserved := b.PendingOutgoing.Units()
		// A fee change replaces the reservation of its group instead of
		// adding to it.
		if r.Group != r.ID {
			old, ok := w.s.active()[r.Group]
			if !ok || old.Source != r.Source || old.Timestamp != r.Timestamp || old.Until != r.Until || !slices.Equal(old.Payments, r.Payments) {
				return nil, ErrConflict
			}
			reserved.Sub(reserved, old.Debit.Units())
		} else if r.Timestamp <= w.s.latest(r.Source, false) { return nil, ErrTimestamp }
		if reserved.Add(reserved, r.Debit.Units()).Cmp(funds(x).Units()) > 0 {
			return nil, ErrFunds
		}
		if w.current() != Unlocked {
			return nil, ErrLocked
		}
		key, err := w.signer(r.Source)
		if err != nil {
			return nil, err
		}
		tx, err := api.Unmarshal(r.Raw)
		if err != nil {
			return nil, err
		}
		if err := ctx.Sign(tx, key); err != nil {
			return nil, err
		}
		if err := ctx.Verify(tx, key.PublicKey()); err != nil {
			return nil, err
		}
		rows[i].Raw, err = api.Marshal(tx)
		if err != nil {
			return nil, err
		}
		rows[i].Status = StatusSigned
		s.Records = append(s.Records, rows[i].clone())
	}
	if err := w.stable(plan.tip); err != nil {
		return nil, err
	}
	// Lock does not wait for this operation.
	if w.current() != Unlocked {
		return nil, ErrLocked
	}
	if err := w.save(s); err != nil {
		return nil, err
	}
	w.log().Debug("[wallet] Transfer signed", "transactions", len(rows))
	return rows, nil
}

// BroadcastTransfer sends exactly one signed part. Repeating it preserves the wire bytes.
func (w *Wallet) BroadcastTransfer(id ID) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.broadcast(id, false)
}

// broadcast submits a stored record and updates its status.
func (w *Wallet) broadcast(id ID, withdrawal bool) error {
	t, err := w.tip()
	if err != nil {
		return err
	}
	i, err := w.find(id)
	if err != nil {
		return err
	}
	s := w.s
	s.Records = slices.Clone(s.Records)
	r := &s.Records[i]
	if !r.Local || (r.Source == "") != withdrawal {
		return ErrInvalid
	}
	if _, ok := s.active()[r.Group]; !ok && !(withdrawal && r.Status == StatusPrepared) {
		return ErrConflict
	}
	if err := api.CheckHeight(t.Height+1, r.Until); err != nil {
		return err
	}
	// The reservation must be durable before the node receives the payment.
	if err := w.confirm(); err != nil {
		return err
	}
	if err := w.backend.Submit(bytes.Clone(r.Raw)); err != nil {
		w.log().Debug("[wallet] Transaction not accepted by the node", "rejected", errors.Is(err, ErrRejected))
		if errors.Is(err, ErrRejected) {
			r.Status = StatusRejected
			w.logStatusChanges(w.s.Records, s.Records)
			return errors.Join(err, w.save(s))
		}
		return err
	}
	w.log().Debug("[wallet] Transaction submitted to the node", "withdrawal", withdrawal)
	// A repeated submission changes nothing.
	if r.Status == StatusPending {
		return nil
	}
	r.Status = StatusPending
	return w.save(s)
}

// PrepareGenesisWithdrawal builds a withdrawal to an owned address and stores
// it. It needs no signature.
func (w *Wallet) PrepareGenesisWithdrawal(source ID, to Payment, until uint64) (Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, err := w.tip()
	if err != nil {
		return Record{}, err
	}
	if !w.s.owns(to.Address) {
		return Record{}, ErrAddress
	}
	if !api.ValidPayment(to.Amount) {
		return Record{}, ErrAmount
	}
	if err := api.CheckHeight(t.Height+1, until); err != nil {
		return Record{}, err
	}
	remaining, err := w.backend.Reserve(source)
	if err != nil {
		return Record{}, err
	}
	if remaining.Cmp(to.Amount) < 0 {
		return Record{}, ErrFunds
	}
	a, err := api.Decode(to.Address)
	if err != nil {
		return Record{}, err
	}
	x, err := w.backend.Account(a)
	if err != nil {
		return Record{}, err
	}
	ts := uint64(time.Now().Unix())
	if ts <= max(x.LastWithdrawal, w.s.latest(to.Address, true)) {
		return Record{}, ErrTimestamp
	}
	tx, err := api.Withdrawal(ts, until, source, api.Recipient{RecipientAddress: a, Amount: to.Amount})
	if err != nil {
		return Record{}, err
	}
	r, err := w.prepare(tx)
	if err != nil {
		return Record{}, err
	}
	if err := w.stable(t); err != nil {
		return Record{}, err
	}
	s := w.s
	s.Records = append(slices.Clone(s.Records), r.clone())
	if err := w.save(s); err != nil {
		return Record{}, err
	}
	return r, nil
}

// BroadcastGenesisWithdrawal submits a stored withdrawal.
func (w *Wallet) BroadcastGenesisWithdrawal(id ID) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.broadcast(id, true)
}
