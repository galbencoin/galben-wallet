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

// pending adds to s the mempool transactions that affect the wallet. The
// positions map locates the records by identifier and is updated here.
func (s *state) pending(ctx context.Context, pool PendingBackend, positions map[ID]int) error {
	txContext := api.Context{ChainID: s.Info.Network.ChainID}
	owned := make(map[Address]bool)
	for _, e := range s.Entries {
		a, err := api.Decode(e.Address)
		if err != nil {
			return err
		}
		owned[a] = true
	}
	return pool.Pending(func(raw []byte) error {
		if err := ctx.Err(); err != nil {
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
		// The record already exists. A confirmation takes precedence.
		if i, ok := positions[id]; ok {
			if s.Records[i].Status != StatusConfirmed {
				s.Records[i].Status = StatusPending
			}
			return nil
		}
		r, err := describe(*s, id, raw)
		if err != nil {
			// The total does not fit in Amount, so no block can include it.
			return nil
		}
		// Two versions of a payment that differ only in the fee share a
		// group.
		if r.Source != "" {
			for _, old := range s.Records {
				if err := ctx.Err(); err != nil {
					return err
				}
				if r.Source == old.Source && r.Timestamp == old.Timestamp && r.Until == old.Until && slices.Equal(r.Payments, old.Payments) {
					r.Group = old.Group
					break
				}
			}
		}
		r.Status = StatusPending
		positions[id] = len(s.Records)
		s.Records = append(s.Records, r)
		return nil
	})
}
