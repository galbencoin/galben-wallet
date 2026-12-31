# galben-transaction

Defines Galben transaction types, encoding and authorization rules.

This repository is an internal Go module of the Galben node (`galben.org/node/internal/transaction`).

## Features

- Transfers, batch transfers, stake deposits, genesis issuances and withdrawals, and protocol-generated payments
- Binary serialization, hashing and signature verification
- Fee, timestamp and validity checks

## Transaction types

Every transaction starts with version `0x01` and its type code. Sizes are in bytes and include the signature when present.

| Code | Type | Signed | Fee | Size |
| --- | --- | --- | --- | ---: |
| `0x01` | `Transfer` | Yes | Yes | 7,317 |
| `0x02` | `FeePayment` | No | No | 66 |
| `0x03` | `BlockSubsidy` | No | No | 66 |
| `0x04` | `StakeDeposit` | Yes | Yes | 7,253 |
| `0x05` | `GenesisIssuance` | No | No | 34 |
| `0x06` | `GenesisWithdrawal` | No | No | 130 |
| `0x08` | `BatchTransfer` | Yes | Yes | 7,255 + 64 per recipient |

Code `0x07` is not assigned. A batch transfer has 2 to 100 distinct recipients and pays one fee.

Transfers and genesis withdrawals can travel individually. The other types only appear inside a block. Use the constructors (`NewTransfer`, `NewBatchTransfer` and so on) to create values that pass the basic checks.

## Encoding

`Marshal` returns the complete transaction. `Unmarshal` requires an exact frame. `DecodePrefix` reads one entry from a block body and returns its length. All three run `ValidateBasic`. `PrefixLen` returns the length of the first entry without decoding or validating it. Use it only to divide blocks that are already validated.

## Identifiers and signatures

`Context` holds the external data needed for hashing and signing. Set the fields that apply to the transaction type:

| Type | Identifier input besides the transaction data |
| --- | --- |
| Transfers, issuances and withdrawals | Chain ID |
| Fee payment and subsidy | Activation timestamp of the block |
| Stake deposit | Chain ID, parent hash, producer public key and activation timestamp |

The identifier is a SHA3-384 digest and never includes the signature. The signature of a stake deposit covers the chain ID, parent and producer, so the authorization is only valid for that parent and producer. `Sign` and `Verify` require the key carried by the transaction.

## Validation

| Function | Checks |
| --- | --- |
| `ValidateBasic` | Version, type, addresses, amounts, recipients and fee |
| `ValidateStandalone` | Basic checks, local clock limit and inclusion window. Only accepts individual types. |
| `ValidateInBlock` | Basic checks, block creation time and inclusion window |
| `CheckValidity` | Inclusion window for one height |
| `TotalFees` | Sum of the fees of a list of transactions |

- Fees range from 1 to 10,000 minimum units, both included.
- Transfers, batch transfers and genesis withdrawals pay at least 10,000 minimum units (0.0001 GLB) to each recipient. `ValidPayment` checks this limit. It does not apply to stake deposits, subsidies or fee payments, and the fees of a block can add up to zero.
- An account needs at least 10,001 minimum units to send a payment, because the fee is added to the minimum. A smaller remainder stays in the account until it receives more funds. A genesis reserve with less than 10,000 units left cannot be withdrawn.
- A transaction is eligible through `ValidUntilHeight`, which can be at most 2,015 heights after the evaluated height (2,016 eligible heights).
- `CheckValidity` returns `ErrValidity` for an expired transaction and `ErrNotYetEligible` when the expiry is still too far ahead. The second error also matches `ErrValidity`, and the transaction can be valid at a later height.
- `ValidateStandalone` accepts timestamps up to 60 seconds ahead of the local clock in production and up to 120 seconds ahead in testnet. `ValidateInBlock` accepts none later than the block.

These functions do not check signatures, balances or replay history. `galben-validation` and `galben-state` perform those checks.

## Flow

```text
sending:    NewTransfer -> Context.Sign -> Marshal -> network or mempool
receiving:  Unmarshal (includes ValidateBasic) -> ValidateStandalone -> Context.Verify -> state checks
in a block: DecodePrefix for each entry -> ValidateInBlock -> Context.Hash and MerkleData -> Merkle root
```

`galben-validation` runs the steps after decoding in that order. The functions in this module never look at balances.

## Ports and adapters

| Port | Direction | Detail |
| --- | --- | --- |
| `Transaction` | Closed interface | Only the seven pointer types of this package implement it. Consumers use type switches. |
| `Context` | Input | Carries the network and block data as values, so hashing and signing do not depend on the chain |

| Module | Relation |
| --- | --- |
| `galben-identity`, `galben-crypto` | Signatures, addresses and identifiers |
| `galben-monetary`, `galben-protocol` | Amounts, binary encoding and clock limit |
| `galben-block` | Encodes and checks the body with this package |
| `galben-mempool`, `galben-mining` | Read fees and sizes, and build the block entries |
| `galben-state` | Applies the effects of each type |
| `galben-node/walletapi` | Exposes the types and constructors that `galben-wallet` uses |

An external signer can call `Context.SigningData` to get the exact message and signing context.

## Example

Save this as `example_test.go` in this directory and run `go test -run Example`.

```go
package transaction_test

import (
	"fmt"

	"galben.org/node/internal/identity"
	"galben.org/node/internal/monetary"
	"galben.org/node/internal/transaction"
)

func Example() {
	key, err := identity.GenerateKey()
	if err != nil {
		panic(err)
	}
	amount, _ := monetary.ParseGLB("2.5")
	fee, _ := monetary.ParseGLB("0.00001")
	to := transaction.Recipient{RecipientAddress: identity.Address{1}, Amount: amount}

	// Valid at the next height (101) and through height 200.
	tx, err := transaction.NewTransfer(1_700_000_000, 200, key.PublicKey(), to, fee)
	if err != nil {
		panic(err)
	}
	ctx := transaction.Context{ChainID: [32]byte{1}}
	if err := ctx.Sign(tx, key); err != nil {
		panic(err)
	}

	raw, _ := transaction.Marshal(tx)
	decoded, err := transaction.Unmarshal(raw)
	fmt.Println(len(raw), err)
	fmt.Println(transaction.ValidateStandalone(decoded, 1_700_000_000, 101))
	fmt.Println(ctx.Verify(decoded, key.PublicKey()))
	// Output:
	// 7317 <nil>
	// <nil>
	// <nil>
}
```

## Requirements

- Go 1.27.4 or later, as specified in `go.mod`.
- The Galben module versions pinned in `go.mod`, from the module cache or a configured proxy. To work on several modules together, add their sibling checkouts to a local Go workspace.

## Build

This is a library, so `go build` only checks that it compiles. Build it once for each profile:

```sh
go build ./...
go build -tags=testnet ./...
```

`codec_bench_test.go` measures the encoder. Run it with `go test -run '^$' -bench . ./...`.

## Testing

Run both build profiles from this repository directory:

```sh
go test ./...
go test -tags=testnet ./...
```

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
