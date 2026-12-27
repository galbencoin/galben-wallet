package wallet

import (
	"context"
	"slices"

	api "galben.org/node/walletapi"
)

// PendingBackend is optional. Only relevant transfers are persisted.
type PendingBackend interface {
	Pending(visit func([]byte) error) error
}

func (s *state) pending(ctx context.Context, pool PendingBackend, positions map[ID]int) error {
	txContext := api.Context{ChainID: s.Info.Network.ChainID}
	return pool.Pending(func(raw []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		tx, err := api.Unmarshal(raw)
		if err != nil {
			return err
		}
		switch tx.(type) {
		case *api.Transfer, *api.BatchTransfer, *api.GenesisWithdrawal:
		default:
			return nil
		}
		id, err := txContext.Hash(tx)
		if err != nil {
			return err
		}
		if i, ok := positions[id]; ok {
			if s.Records[i].Status != StatusConfirmed {
				s.Records[i].Status = StatusPending
			}
			return nil
		}
		r, err := describe(*s, id, raw)
		if err != nil {
			return err
		}
		if !s.owns(r.Source) && !slices.ContainsFunc(r.Payments, func(p Payment) bool { return s.owns(p.Address) }) {
			return nil
		}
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
