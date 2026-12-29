# galben-wallet

Deterministic Galben wallets with encrypted local storage and local signing.

The Go module is `galben.org/wallet`. It is a library for a trusted host application, such as `galbend`. It contains no command-line interface, RPC server, network listener or miner transport.

This implementation requires integration testing and a security review before use with real funds.

## Features

- 24-word BIP39 recovery phrases and deterministic ML-DSA-87 keys
- Encrypted wallet files, backups and password changes
- Watch-only wallets
- Balances, history and pending transactions from a local node
- Transfers, fee changes, genesis withdrawals and stake authorizations

## Requirements

- Go 1.27.4 or later, as specified in `go.mod`.
- The module versions pinned in `go.mod`, from the module cache or a configured proxy.
- A local filesystem with reliable exclusive locking, hard links and atomic rename.

The wallet uses only the public package `galben.org/node/walletapi`. The ledger adapter is a separate package, so offline consumers do not import the ledger.

## Integration example

```go
package example

import (
	"galben.org/node"
	"galben.org/wallet"
)

func CreateWallet(n *node.Node, path string, password []byte) (*wallet.Wallet, string, error) {
	expected, err := node.CompiledWalletNetwork()
	if err != nil {
		return nil, "", err
	}
	backend, err := n.WalletBackend()
	if err != nil {
		return nil, "", err
	}
	tip, err := backend.Tip()
	if err != nil {
		return nil, "", err
	}
	if tip.Network != expected {
		return nil, "", wallet.ErrNetwork
	}
	return wallet.Create(path, password, wallet.Config{
		Network:        expected,
		Backend:        backend,
		CreationHeight: tip.Height,
	})
}
```

Take the expected chain ID and original genesis hash from trusted network configuration. Both must be nonzero. Use a separate file for each network, for example `personal.glbwallet`. Addresses use the same display prefix on every network, so verify the intended network before approving a payment.

Start the node with the address and transaction indexes enabled. Close the wallet before closing the node.

## Lifecycle

| Function | Behavior |
| --- | --- |
| `GenerateMnemonic` | Returns a recovery phrase without creating a wallet. Save it privately before calling `Restore` to avoid a wallet without a backup. |
| `Create` | Creates a locked wallet and returns its recovery phrase once |
| `Restore` | Creates a locked wallet with the first address of an existing phrase |
| `CreateWatchOnly` | Stores a fixed list of unique public addresses. The wallet cannot be unlocked. |
| `Open` | Authenticates the password and decrypts the metadata. The signing seed stays encrypted. |
| `Unlock` | Opens a full session. A zero duration selects five minutes. |
| `UnlockStaking` | Opens a session limited to one staking policy |
| `Lock` | Clears the signing seed and the policy from memory |
| `ChangePassword` | Rotates both encryption keys and locks the wallet |
| `Backup` | Writes an encrypted copy to a new file |
| `Close` | Locks the wallet and releases its file. Always call it. |

- `Mode` returns `Locked`, `Unlocked`, `StakingOnly` or `WatchOnly`. `Info` returns the public metadata.
- Show the recovery phrase privately, confirm an offline backup and never log it. The caller owns its password buffers.
- A metadata key remains in memory until `Close`, because balances and history need it. Go cannot guarantee the complete erasure of compiler, library or string copies.
- Creation and backup refuse to replace files. The adjacent `.lock` file can remain after `Close`. Do not open the same wallet through several links, and never copy a `Wallet` value.
- Old backups keep their original password. The recovery phrase restores only the keys. Keep backups for labels, stake grants, pending signatures, history and the highest allocated index.
- Restoring an old backup can discard reservations of funds. Never sign with two copies of a wallet at the same time.

## Addresses

`NewAddress` derives and stores the next address and needs a full session. `SetAddress` changes the label and the archived state. Archived addresses still count in balances and recovery.

After `Restore`, unlock the wallet, call `Discover(lastIndex, gap)` and then `Sync`. The scan includes `lastIndex`, and a zero gap selects 100. It can miss a used address after a longer unused range. If you know the last index and no history service is available, generate the addresses with `NewAddress`. `CreationHeight` is informational.

## Synchronization and queries

The backend is trusted and is set when the wallet is created or opened. `Sync` checks the hashes of confirmed records, detects reorganizations and stores the updated history. It never runs in the background. Call it again if it returns `ErrBackend`, which can mean that the tip changed. If the backend also implements `PendingBackend`, `Sync` includes the transactions in the local mempool that affect the wallet.

| Function | Result |
| --- | --- |
| `Balance(address)` | Balance of one address, or of the whole wallet with an empty string |
| `History(offset, limit)` | Records with unconfirmed ones first, then by descending height |
| `PendingHistory(offset, limit)` | Pending transactions and unresolved local ones |
| `CachedHistory(offset, limit)` | Stored height and records, without contacting the backend |
| `Addresses` | Stored addresses with their labels and archived state |

`SyncContext` and `BalanceContext` accept a context for cancellation.

- `Available`, `Locked` and `Immature` are separate confirmed amounts, and `Total` is their sum. `Spendable` subtracts active outgoing reservations, including fees. `PendingIncoming` is informational.
- A record is `prepared`, `signed`, `pending`, `confirmed`, `expired`, `rejected`, `replaced` or `orphaned`.
- A pruned node cannot rebuild missing history. Use a node with complete history and indexes for a full recovery.
- Each `Sync` scans the retained movements and rewrites the encrypted file, which is limited to 128 MiB. The current design is intended for wallets with a limited history.
- `ParseAmount` accepts exact decimal GLB strings.

## Payments

Call `Sync` before preparing a payment and after each tip change. The caller chooses the last eligible height and the fee of each transaction. Review `Plan.Parts` and `Plan.TotalFee` before signing.

```go
func Review(w *wallet.Wallet, recipient, value, fee string, until uint64) (wallet.Plan, error) {
	amount, err := wallet.ParseAmount(value)
	if err != nil {
		return wallet.Plan{}, err
	}
	cost, err := wallet.ParseAmount(fee)
	if err != nil {
		return wallet.Plan{}, err
	}
	return w.PrepareTransfer(wallet.Request{
		Payments:         []wallet.Payment{{Address: recipient, Amount: amount}},
		Fee:              cost,
		ValidUntilHeight: until,
	})
}
```

1. `PrepareTransfer` selects the source addresses. If no single address can cover the payment, the plan contains one transaction per source, each with its own fee. A request accepts up to 100 distinct recipients.
2. After explicit user approval, `SignTransfer` signs every part of the plan and stores the records before returning them.
3. `BroadcastTransfer` submits one signed record by its ID. Call it for each part. Parts are independent, so a payment can be confirmed partially.

- Preparing and signing a transfer needs a full session. Broadcasting a signed record does not.
- Automatic selection excludes archived addresses and recipients. An explicit `Source` can be an archived address.
- Prepared payment plans stay in memory and do not reserve funds. If the tip changes, prepare and review the plan again.
- Two transactions from the same source need different timestamps in seconds. `ErrTimestamp` means that the caller must wait for the next second.
- A successful broadcast means that the local mempool admitted the transaction. The host is responsible for relaying it.
- `PrepareFeeChange` creates a new version of a signed transfer with another fee. It keeps the recipients, timestamp and expiry. The mempool only accepts a replacement whose fee is at least 10% higher, rounded up, or the maximum fee. All versions share the largest active reservation.
- Rejected transactions can still be valid on other nodes. Their reservations remain until confirmation or expiry.
- Check the history before retrying an uncertain broadcast or replacing an expired payment. The wallet does not choose fees or replace expired payments automatically.

`PrepareGenesisWithdrawal` takes an issuance ID, a payment to an owned address and the last eligible height. Submit the returned ID with `BroadcastGenesisWithdrawal`. These public requests have no signature or fee, do not guarantee that the funds remain available and work while the wallet is locked.

## Stake authorization

`AuthorizeStake` requires a full session and explicit human approval. For unattended operation, call `UnlockStaking` with a policy and expose only `AuthorizeAutomaticStake` to a trusted request handler. The policy sets the allowed producers, the source address, the maximum stake and fee, the minimum remaining balance and a future expiry.

- The request must match the network and the active parent.
- The wallet permits one distinct authorization per source, producer and parent. Retries with identical terms are allowed. Different producers can be authorized for the same parent.
- The amount and fee must be covered by the spendable balance of the source.
- The result is a signed deposit for the producer. It is not submitted to the mempool.
- An expired policy prevents new signatures but cannot revoke signatures that were already delivered.

The host must enforce access control. The policy is application-level isolation.

## Errors

| Error | Meaning |
| --- | --- |
| `ErrInvalid` | Invalid input |
| `ErrLocked` | The current mode does not permit the operation |
| `ErrAuth` | Wrong password or damaged file |
| `ErrNetwork` | The chain ID or genesis does not match |
| `ErrBusy` | The wallet is already open |
| `ErrBackend` | The backend is unavailable or the tip changed. Retry. |
| `ErrFunds` | Insufficient spendable balance |
| `ErrTimestamp` | Wait for a later second |
| `ErrPolicy` | Stake authorization denied |
| `ErrRejected` | The node rejected the transaction |
| `ErrConflict` | Outdated plan or conflicting transaction |

## Version 1 interoperability

- **Recovery phrase.** Generate 256 bits of entropy and use the standard English BIP39 list, 24 words and an empty BIP39 passphrase. Do not change the default word list of the dependency while the process runs. The wallet password is independent.
- **Keys.** Derive each 32-byte child seed with HKDF-SHA-512. The input key material is the 64-byte BIP39 seed and the salt is the raw 32-byte chain ID. The info value is the ASCII text `GALBEN_WALLET_MLDSA87_V1` followed by the index as an eight-byte big-endian unsigned integer, starting at zero. Use the child seed to create the ML-DSA-87 key. This derivation is specific to Galben.
- **Storage.** Use Argon2id with 64 MiB, three passes, four lanes and a new 16-byte salt. Split the 64-byte output into a metadata key and a seed key. Each encrypted value uses XChaCha20-Poly1305 and starts with a new 24-byte nonce. The canonical JSON header is authenticated with the outer payload, and the inner seed authenticates the wallet ID. Only the version 1 profile is accepted.

Authentication does not detect the replacement of the complete file with an older copy.

`testdata/derivation-v1.json` contains public test vectors that are not safe for funds. They were calculated independently with Python cryptography and OpenSSL. The tests compare four child seeds and addresses, including an index above 32 bits.

## Testing

Run both build profiles from this repository directory:

```sh
go test ./...
go test -tags=testnet ./...
go vet ./...
```

To test local changes in the sibling `galben-node` and `galben-identity` checkouts, run:

```sh
sh verify-local.sh
```

The script creates a temporary Go workspace, runs the identity, `walletapi` and wallet tests with `go vet`, and removes the workspace. If the checkouts are in other locations, pass the node and identity directories as arguments. An existing `go.work` is not used.

After publishing a new node revision, update the pinned version with `go get galben.org/node@REVISION` and `go mod tidy`, and run the tests again with `GOWORK=off`. Do not publish local `replace` directives.
