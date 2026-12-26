package wallet

import (
	"slices"

	api "galben.org/node/walletapi"
)

// PendingBackend is optional. Only relevant transfers are persisted.
type PendingBackend interface {
	Pending(visit func([]byte) error) error
}

func (s *state) pending(pool PendingBackend, positions map[ID]int) error {
	ctx := api.Context{ChainID: s.Info.Network.ChainID}
	return pool.Pending(func(raw []byte) error {
		tx, err := api.Unmarshal(raw)
		if err != nil {
			return err
		}
		switch tx.(type) {
		case *api.Transfer, *api.BatchTransfer, *api.GenesisWithdrawal:
		default:
			return nil
		}
		id, err := ctx.Hash(tx)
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
