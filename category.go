package wallet

import (
	"math/big"

	api "galben.org/node/walletapi"
)

// Category is the meaning of a record for the owner of the wallet.
type Category string

// Possible categories.
const (
	CategoryReceived          Category = "received"
	CategorySent              Category = "sent"
	CategoryInternal          Category = "internal"
	CategoryGenesisWithdrawal Category = "genesis_withdrawal"
	CategoryReward            Category = "reward"
	CategoryStake             Category = "stake"
)

// Categorize returns the category of a record and the amount to show with it.
// The amount never includes the fee. For a sent payment, it leaves out the part
// that returns to the wallet. For an internal one, it is what changes address.
func (w *Wallet) Categorize(r Record) (Category, Amount) {
	owned := w.view().owned()
	own, others := new(big.Int), new(big.Int)
	for _, p := range r.Payments {
		if owned[p.Address] {
			own.Add(own, p.Amount.Units())
		} else {
			others.Add(others, p.Amount.Units())
		}
	}
	switch r.Type {
	case api.TypeStakeDeposit:
		deposit, _ := r.Debit.Sub(r.Fee)
		return CategoryStake, deposit
	case api.TypeBlockSubsidy, api.TypeFeePayment:
		return CategoryReward, saturate(own)
	case api.TypeGenesisWithdrawal:
		return CategoryGenesisWithdrawal, saturate(own)
	}
	switch {
	case !owned[r.Source]:
		return CategoryReceived, saturate(own)
	case others.Sign() == 0:
		return CategoryInternal, saturate(own)
	default:
		return CategorySent, saturate(others)
	}
}
