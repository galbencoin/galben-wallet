# galben-protocol

Provides common Galben protocol definitions and binary encoding utilities.

This repository is an internal Go module of the Galben node (`galben.org/node/internal/protocol`).

## Features

- Network configuration and consensus parameters
- Block timing and activation rules
- Binary encoding and decoding

## Network configuration

`NetworkConfig` identifies an existing network by its mode, 32-byte chain ID, genesis block hash and difficulty parameters. Its `Validate` method rejects missing identifiers, invalid difficulty parameters and a mode that does not match the compiled profile.

- `NewTestNetwork` defaults to base difficulty 10 and a growth interval of 105,120 blocks.
- `NewProductionNetwork` requires explicit difficulty parameters and has no fallback.
- `BlockRules` holds experimental testnet settings. The zero value selects the compiled rules. Other values are rejected outside testnet. Explicit settings replace all fields. Consumers must call `block.ValidateRules(block.RulesFor(cfg))` to check individual ranges.

## Network build profiles

`CompiledNetworkMode` selects the production profile by default and the test profile with `-tags=testnet`. The same tag selects these values in other modules, so build every module with the same tag:

| Profile | Minimum block interval (`galben-block`) | Genesis issuances (`galben-monetary`) |
| --- | ---: | ---: |
| Production (default) | 300 s | 10 of 100 GLB |
| Testnet (`-tags=testnet`) | 10 s | 1,000 of 1 GLB |

Both profiles issue 1,000 GLB at genesis. Use the original signed genesis of the selected profile, with its matching chain ID and genesis hash.

Use identical consensus settings on every peer and restart. Changing consensus, including the switch from base difficulty 1,000 to 10, requires a separate testnet with a distinct chain ID, a new signed genesis and empty data directories. Overrides alone do not create a new identity. The GLB5:2 record layout is unchanged, but the database checks both difficulty parameters when reopened. Do not reuse or automatically erase an existing database.

## Block timing

Timestamps are in Unix seconds. An ordinary block activates at the next multiple of the block interval strictly after its creation time.

`BlockInterval.CheckBlock` returns one of these results:

| Status | Meaning |
| --- | --- |
| `TimeInvalid` | Creation precedes the activation of the parent, or the activation timestamp is wrong. |
| `PendingValidation` | The creation time is more than 60 seconds ahead of the local clock in production or more than 120 seconds ahead in testnet. |
| `PendingActivation` | The block can be validated but not yet incorporated. |
| `TimeReady` | The activation time has been reached. |

`WithinClockLimit` applies the same inclusive limit for the selected profile to standalone transactions. `BlockInterval.CheckGenesis` requires an aligned timestamp equal to the activation timestamp and does not read the local clock.

## Binary encoding

`Encoder` appends big-endian integers and fixed-size fields without padding or length prefixes. `Decoder` reads one frame. A failed read consumes no bytes, and `Finish` returns `ErrTrailingData` if any bytes remain.

## Requirements

- Go 1.27.4 or later, as specified in `go.mod`.
- The `galben-poas-pow` and `galben-monetary` module versions pinned in `go.mod`, from the module cache or a configured proxy, or their sibling checkouts in a local Go workspace.

## Testing

For sibling checkouts without an existing workspace, run this from their parent directory. If you already have a workspace, use `go work use` to add missing modules instead.

```sh
go work init ./galben-protocol ./galben-poas-pow ./galben-monetary
cd galben-protocol
```

Run both build profiles from this repository directory:

```sh
go test ./...
go test -tags=testnet ./...
```

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
