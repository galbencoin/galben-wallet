package wallet

import (
	"crypto/sha256"
	"slices"
	"time"

	api "galben.org/node/walletapi"
)

type StakePolicy struct {
	Enabled bool
	AllowedProducers []PublicKey
	SourceAddress string
	MaximumStake, MaximumFee, MinimumRemainingBalance Amount
	ExpiresAt time.Time
}

type StakeRequest struct {
	Network Network
	Parent [64]byte
	Producer PublicKey
	Source string
	Amount, Fee Amount
}

type grant struct {
	Parent [64]byte
	Producer [32]byte
	Source string
	Amount, Fee Amount
}

// UnlockStaking enables an in-memory policy only for the current session.
func (w *Wallet) UnlockStaking(password []byte, policy StakePolicy) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	ttl := time.Until(policy.ExpiresAt)
	if !policy.Enabled || !w.s.owns(policy.SourceAddress) || ttl <= 0 ||
		len(policy.AllowedProducers) == 0 || policy.MaximumStake == (Amount{}) || !api.ValidFee(policy.MaximumFee) {
		return ErrPolicy
	}
	policy.AllowedProducers = slices.Clone(policy.AllowedProducers)
	if err := w.unlock(password, ttl, StakingOnly); err != nil {
		return err
	}
	w.policy = policy
	return nil
}

// AuthorizeStake is a manual operation. Never expose it to an untrusted miner.
func (w *Wallet) AuthorizeStake(req StakeRequest) ([]byte, error) {
	return w.authorize(req, Unlocked)
}

// AuthorizeAutomaticStake fails closed even when a full session is open.
func (w *Wallet) AuthorizeAutomaticStake(req StakeRequest) ([]byte, error) {
	return w.authorize(req, StakingOnly)
}

func (w *Wallet) authorize(req StakeRequest, required Mode) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current() != required {
		return nil, ErrLocked
	}
	t, err := w.tip()
	if err != nil {
		return nil, err
	}
	if req.Network != t.Network || req.Parent != t.Hash || req.Producer == (PublicKey{}) || !w.s.owns(req.Source) {
		return nil, ErrPolicy
	}
	var floor Amount
	if required == StakingOnly {
		p := w.policy
		if !p.Enabled || req.Source != p.SourceAddress || !slices.Contains(p.AllowedProducers, req.Producer) ||
			req.Amount.Cmp(p.MaximumStake) > 0 || req.Fee.Cmp(p.MaximumFee) > 0 {
			return nil, ErrPolicy
		}
		floor = p.MinimumRemainingBalance
	}
	a, err := api.Decode(req.Source)
	if err != nil {
		return nil, err
	}
	x, err := w.backend.Account(a)
	if err != nil {
		return nil, err
	}
	b, err := w.balance(req.Source, x)
	if err != nil {
		return nil, err
	}
	cost, err := req.Amount.Add(req.Fee)
	if err != nil {
		return nil, err
	}
	left, err := b.Spendable.Sub(cost)
	if err != nil || left.Cmp(floor) < 0 {
		return nil, ErrFunds
	}
	// Distinct authorizations for one producer and parent could be combined.
	g := grant{req.Parent, sha256.Sum256(req.Producer[:]), req.Source, req.Amount, req.Fee}
	known := false
	for _, old := range w.s.Grants {
		if old.Parent == g.Parent && old.Producer == g.Producer && old.Source == g.Source {
			if old != g {
				return nil, ErrConflict
			}
			known = true
		}
	}
	if w.current() != required {
		return nil, ErrLocked
	}
	key, err := w.signer(req.Source)
	if err != nil {
		return nil, err
	}
	tx, err := api.Deposit(key.PublicKey(), req.Amount, req.Fee)
	if err != nil {
		return nil, err
	}
	ctx := api.Context{ChainID: t.Network.ChainID, PreviousBlockHash: req.Parent, PublicKey: req.Producer}
	if err = ctx.Sign(tx, key); err != nil {
		return nil, err
	}
	if err = ctx.Verify(tx, key.PublicKey()); err != nil {
		return nil, err
	}
	raw, err := api.Marshal(tx)
	if err != nil {
		return nil, err
	}
	if err = w.stable(t); err != nil {
		return nil, err
	}
	if w.current() != required {
		return nil, ErrLocked
	}
	if !known {
		s := w.s
		s.Grants = append(slices.Clone(s.Grants), g)
		if err = w.save(s); err != nil {
			return nil, err
		}
	}
	return raw, nil
}
