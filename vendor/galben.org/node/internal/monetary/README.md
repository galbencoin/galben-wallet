# galben-monetary

Defines monetary amounts and issuance calculations for Galben.

This repository is an internal Go module of the Galben node (`galben.org/node/internal/monetary`).

## Features

- GLB amount parsing, formatting and arithmetic
- Genesis monetary parameters
- Block subsidies and fee history calculations

## Requirements

- Go 1.27.4 or later, as specified in `go.mod`.

The module uses only the Go standard library.

## Amounts

One GLB equals 100,000,000 minimum units. An `Amount` stores an unsigned
128-bit integer in 16 bytes, most significant byte first. `String` always
prints eight fractional digits.

`ParseGLB` requires decimal digits before the optional decimal point and at
least one digit after it when present. Leading zeros are allowed. Extra
fractional digits beyond eight must all be zero. For example, `1.0000000100`
is exact. Signs, whitespace, exponents and inexact amounts are rejected.

`Add`, `Sub` and `MulDivFloor` check the result and return `ErrOverflow` or
`ErrUnderflow` instead of wrapping. `Sum` and `Units` return a `big.Int`, so
totals can exceed one `Amount`. `FromUnits` converts a result back.

## Genesis and rewards

| Build profile | Genesis issuances | GLB per issuance | Total GLB |
| --- | ---: | ---: | ---: |
| Mainnet (default) | 10 | 100 | 1,000 |
| Testnet (`-tags=testnet`) | 1,000 | 1 | 1,000 |

`BaseSubsidy`, `MedianFees` and `BlockSubsidy` implement the following rules.

Genesis at height 0 has no block subsidy. For ordinary blocks, the base
starts at 10 GLB and falls by 10% every 105,120 blocks, first at height
105,120. Apply all reductions as an exact ratio and round down once to
minimum units. The base reaches its permanent 1 GLB floor at height 2,312,640.

Heights 1 through 2,016 ignore fee history. Starting at height 2,017, pass
exactly the previous 2,016 ordinary blocks' fee totals from the same branch,
including zeros. Any other number of values is an error. The median is the
average of the two middle sorted values, rounded down. Deduct half the median,
capped at half the base, rounding each half down to minimum units. The
resulting subsidy cannot fall below 1 GLB.

The current block's fees are paid separately. Both payments from height H
can first be spent at height H + 1.

## Flow

`BlockSubsidy` calculates the subsidy of an ordinary block in this order:

```text
height ---------> BaseSubsidy ---------------> base
last 2,016 fees -> MedianFees -> median / 2 -> discount, at most base / 2
base - discount -> at least 1 GLB -----------> subsidy
```

`galben-mining` uses it to build the subsidy payment and `galben-state` repeats the calculation to check the block.

## Ports and adapters

This module has no outbound ports and does not import any other Galben module. All its functions are pure.

| Consumer | Uses |
| --- | --- |
| `galben-transaction`, `galben-block`, `galben-genesis` | `Amount` fields and genesis constants |
| `galben-poas-pow`, `galben-poas-pos` | Fee totals and `BaseSubsidy` |
| `galben-state`, `galben-mining` | `BlockSubsidy`, `Sum` and `RewardMaturityBlocks` |
| `galben-node` | `ParseGLB` and `FromUnits` for values entered by users |

## Example

Save this as `example_test.go` in this directory and run `go test -run Example`.

```go
package monetary_test

import (
	"fmt"

	"galben.org/node/internal/monetary"
)

func Example() {
	a, err := monetary.ParseGLB("1.5")
	if err != nil {
		panic(err)
	}
	half, _ := a.MulDivFloor(1, 2)
	fmt.Println(a, half, half.Units())

	// Early blocks do not need the fee history.
	subsidy, _ := monetary.BlockSubsidy(100, nil)
	fmt.Println(subsidy)
	// Output:
	// 1.50000000 0.75000000 75000000
	// 10.00000000
}
```

## Build

This is a library, so `go build` only checks that it compiles. Build it once
for each profile:

```sh
GOWORK=off go build ./...
GOWORK=off go build -tags=testnet ./...
```

## Testing

Run both profiles from this directory in isolation.

```sh
GOWORK=off go test ./...
GOWORK=off go test -tags=testnet ./...
```

For integration tests with sibling Galben modules, use a shared Go workspace
that includes this module and the consumers under test. Run the tests from
each consumer directory with workspace mode enabled.

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
