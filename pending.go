package wallet

import (
	"context"
	"slices"

	api "galben.org/node/walletapi"
)

// PendingBackend is optional. Only relevant transfers are persisted. They can
// come from senders without funds.
type PendingBackend interface {
	Pending(visit func([]byte) error) error
}

// observePool returns the mempool transactions that affect the wallet. It holds
// no mutex.
func (w *Wallet) observePool(ctx context.Context, s state, pool PendingBackend) ([]Record, error) {
	var found []Record
	txContext := api.Context{ChainID: s.Info.Network.ChainID}
	owned := make(map[Address]bool)
	for _, e := range s.Entries {
		a, err := api.Decode(e.Address)
		if err != nil {
			return nil, err
		}
		owned[a] = true
	}
	err := pool.Pending(func(raw []byte) error {
		if err := w.interrupted(ctx); err != nil {
			return err
		}
		tx, err := api.Unmarshal(raw)
		if err != nil {
			return err
		}
		// Ignore the transactions that do not involve any address of the
		// wallet.
		var relevant bool
		switch t := tx.(type) {
		case *api.Transfer:
			relevant = owned[t.RecipientAddress] || owned[api.AddressOf(t.SenderPublicKey)]
		case *api.BatchTransfer:
			relevant = owned[api.AddressOf(t.SenderPublicKey)] ||
				slices.ContainsFunc(t.Recipients, func(r api.Recipient) bool { return owned[r.RecipientAddress] })
		case *api.GenesisWithdrawal:
			relevant = owned[t.RecipientAddress]
		}
		if !relevant {
			return nil
		}
		id, err := txContext.Hash(tx)
		if err != nil {
			return err
		}
		r, err := describe(s, id, raw)
		if err != nil {
			// The total does not fit in Amount, so no block can include it.
			return nil
		}
		r.Status = StatusPending
		found = append(found, r)
		return nil
	})
	return found, err
}

// addPending merges the observed transactions of the mempool. The positions map
// locates the records by identifier and is updated here.
func (s *state) addPending(found []Record, positions map[ID]int) {
	// Two versions of a payment that differ only in the fee share a group.
	type version struct {
		source           string
		timestamp, until uint64
	}
	versions := make(map[version][]Record)
	if len(found) != 0 {
		for _, r := range s.Records {
			if r.Source != "" {
				k := version{r.Source, r.Timestamp, r.Until}
				versions[k] = append(versions[k], r)
			}
		}
	}
	for _, r := range found {
		// The record already exists. A confirmation takes precedence.
		if i, ok := positions[r.ID]; ok {
			if s.Records[i].Status != StatusConfirmed {
				s.Records[i].Status = StatusPending
			}
			continue
		}
		if r.Source != "" {
			k := version{r.Source, r.Timestamp, r.Until}
			for _, old := range versions[k] {
				if slices.Equal(r.Payments, old.Payments) {
					r.Group = old.Group
					break
				}
			}
			versions[k] = append(versions[k], r)
		}
		positions[r.ID] = len(s.Records)
		s.Records = append(s.Records, r)
	}
}
