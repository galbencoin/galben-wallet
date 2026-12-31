package wallet

import (
	"crypto/sha256"
	"slices"
	"time"

	api "galben.org/node/walletapi"
)

// StakePolicy limits what an unattended session can sign.
type StakePolicy struct {
	Enabled bool
	AllowedProducers []PublicKey
	SourceAddress string
	MaximumStake, MaximumFee, MinimumRemainingBalance Amount
	ExpiresAt time.Time
}

// StakeRequest describes the deposit that a producer needs for one block.
type StakeRequest struct {
	Network Network
	Parent [64]byte
	Producer PublicKey
	Source string
	Amount, Fee Amount
}

// grant records an authorization that has already been signed.
type grant struct {
	Parent [64]byte
	Producer [32]byte
	Source string
	Amount, Fee Amount
	// Height belongs to Parent. Files from earlier versions do not have it.
	Height uint64
}

// grantDepth is the number of blocks after which a grant is forgotten.
const grantDepth = 2016

// UnlockStaking enables an in-memory policy only for the current session. A full
// session that is already open stays open. Call Lock first to end it.
func (w *Wallet) UnlockStaking(password []byte, policy StakePolicy) error {
	// Read the counter before waiting, so that a later Lock cancels this
	// unlock.
	locks := w.lockCount()
	w.mu.Lock()
	defer w.mu.Unlock()
	ttl := time.Until(policy.ExpiresAt)
	if !policy.Enabled || !w.s.owns(policy.SourceAddress) || ttl <= 0 ||
		len(policy.AllowedProducers) == 0 || policy.MaximumStake == (Amount{}) || !api.ValidFee(policy.MaximumFee) {
		return ErrPolicy
	}
	policy.AllowedProducers = slices.Clone(policy.AllowedProducers)
	return w.unlock(password, ttl, StakingOnly, policy, locks)
}

// AuthorizeStake is a manual operation. Never expose it to an untrusted miner.
func (w *Wallet) AuthorizeStake(req StakeRequest) ([]byte, error) {
	return w.authorize(req, Unlocked)
}

// AuthorizeAutomaticStake fails closed even when a full session is open.
func (w *Wallet) AuthorizeAutomaticStake(req StakeRequest) ([]byte, error) {
	return w.authorize(req, StakingOnly)
}

// authorize checks a request, signs the deposit and stores the grant before
// returning it.
func (w *Wallet) authorize(req StakeRequest, required Mode) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.session.Lock()
	allowed, p := w.allows(required), w.policy
	w.session.Unlock()
	if !allowed {
		return nil, ErrLocked
	}
	t, err := w.tip()
	if err != nil {
		return nil, err
	}
	// The authorization is only useful for the current tip.
	if req.Network != t.Network || req.Parent != t.Hash || req.Producer == (PublicKey{}) || !w.s.owns(req.Source) {
		return nil, ErrPolicy
	}
	var floor Amount
	// An automatic session applies every limit of its policy.
	if required == StakingOnly {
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
	// The block releases the deposit of its parent, so it can be used again.
	left, err := b.usable(x).Sub(cost)
	if err != nil || left.Cmp(floor) < 0 {
		return nil, ErrFunds
	}
	// Distinct authorizations for one producer and parent could be combined.
	g := grant{req.Parent, sha256.Sum256(req.Producer[:]), req.Source, req.Amount, req.Fee, t.Height}
	var grants []grant
	known := false
	for _, old := range w.s.Grants {
		if old.Parent == g.Parent && old.Producer == g.Producer && old.Source == g.Source {
			if old.Amount != g.Amount || old.Fee != g.Fee {
				return nil, ErrConflict
			}
			known = true
		}
		if old.Height == 0 { old.Height = t.Height }
		if t.Height <= old.Height || t.Height-old.Height <= grantDepth { grants = append(grants, old) }
	}
	// Lock can be called at any time, so check the mode again before signing.
	if !w.can(required) {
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
	// Discard the signature if the tip changed in the meantime.
	if err = w.stable(t); err != nil {
		return nil, err
	}
	if !w.can(required) {
		return nil, ErrLocked
	}
	// Save the grant first. Without it, a second request could get different
	// terms.
	if !known {
		s := w.s
		s.Grants = append(grants, g)
		err = w.save(s)
	} else {
		err = w.confirm()
	}
	if err != nil {
		return nil, err
	}
	w.log().Debug("[wallet] Stake authorized", "automatic", required == StakingOnly, "repeated", known, "height", t.Height)
	return raw, nil
}
