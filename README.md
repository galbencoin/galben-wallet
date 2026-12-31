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
- A local filesystem with reliable exclusive locking, hard links and atomic rename. Outside Windows, it must also support the synchronization of directories, and the process must be able to read the wallet directory.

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

## Architecture

The wallet is a library that signs locally. It knows the chain only through the `Backend` port.

```text
host application
  |  Create, Open, Unlock, PrepareTransfer, SignTransfer...
  v
Wallet -- state in memory -- encrypted file (.glbwallet) and lock file (.lock)
  |
  |  Backend: Tip, Account, Reserve, ActiveHash, Movements, Submit
  v
walletapi/ledger.Adapter in galben-node -> ledger of the running node
```

### Ports and adapters

| Port | Direction | Adapter |
| --- | --- | --- |
| `Backend` | Outbound, required for online operations | `Node.WalletBackend()`. A nil backend allows offline operations only. |
| `PendingBackend` | Outbound, optional | Same adapter. `Sync` detects it with a type assertion. |
| `SnapshotBackend`, `HistoryBackend`, `RangeBackend` of `walletapi` | Outbound, optional | Same adapter. They give balances at a fixed tip, detect pruned blocks and avoid reading the whole history again. |
| `Config.Synchronized` | Outbound, optional | Reports whether the node has the current chain. A discovery is only final if it does. |
| Wallet file | Outbound | `storage.go`: Argon2id, XChaCha20-Poly1305 and atomic replacement |
| `github.com/gofrs/flock` | Outbound | Exclusive use of the wallet file |
| `Config.Logger` | Outbound, optional | `[wallet]` messages with states, counts and progress, never addresses, amounts or identifiers |
| `Wallet` methods | Inbound | `galben-daemon`, for its wallet actions and RPC queries |

The module opens no network port.

### Flow of a payment

```text
Sync -> PrepareTransfer -> review Plan -> SignTransfer -> BroadcastTransfer -> Node.BroadcastTransaction
        choose sources                    save records     local mempool        other nodes
```

The signed records are on disk before any byte is returned. After a failure, `PendingHistory` shows which payments may still be confirmed.

### Files

| File | Responsibility |
| --- | --- |
| `types.go` | Public types, the `Backend` port and errors |
| `seed.go` | Recovery phrase and key derivation |
| `storage.go` | Encryption, file replacement, backup and password change |
| `wallet.go` | Life cycle, sessions and addresses |
| `history.go`, `pending.go` | Synchronization, records, balances and discovery |
| `category.go` | Meaning of each record for the owner |
| `transfer.go` | Payments, fee changes and genesis withdrawals |
| `stake.go` | Stake authorizations |
| `logging.go` | Messages, and progress of the scans |

## Offline example

This program creates a wallet without a node and prints its first address. Use the identity of the real network, for example the result of `node.CompiledWalletNetwork()`:

```go
package main

import (
	"fmt"
	"log"
	"os"

	"galben.org/wallet"
)

func create(path string, password []byte, network wallet.Network) error {
	phrase, err := wallet.GenerateMnemonic()
	if err != nil {
		return err
	}
	// Save the phrase before the wallet exists, so that it is never lost.
	if err := os.WriteFile(path+".recovery", []byte(phrase), 0o600); err != nil {
		return err
	}
	w, err := wallet.Restore(path, password, wallet.Config{Network: network}, phrase)
	if err != nil {
		return err
	}
	fmt.Println(w.Addresses()[0].Address)
	return w.Close()
}

func main() {
	network := wallet.Network{ChainID: [32]byte{1}, Genesis: [64]byte{1}} // Example values only.
	if err := create("personal.glbwallet", []byte("use a strong password"), network); err != nil {
		log.Fatal(err)
	}
}
```

## Lifecycle

| Function | Behavior |
| --- | --- |
| `GenerateMnemonic` | Returns a recovery phrase without creating a wallet. Save it privately before calling `Restore` to avoid a wallet without a backup. |
| `Create` | Creates a locked wallet and returns its recovery phrase once. With `ErrUncertain` it returns the phrase without a wallet. |
| `CreateFromMnemonic` | Creates a locked wallet with a phrase that `GenerateMnemonic` has just returned |
| `Restore` | Creates a locked wallet with the first address of an existing phrase, and marks its discovery as pending |
| `CreateWatchOnly` | Stores a fixed list of unique public addresses. The wallet cannot be unlocked. |
| `Open` | Authenticates the password and decrypts the metadata. The signing seed stays encrypted. |
| `Unlock` | Opens a full session. A zero duration selects five minutes. |
| `UnlockStaking` | Opens a session limited to one staking policy. It is independent of the full one. |
| `Authenticate` | Checks the password without opening a session |
| `Lock` | Ends both sessions and clears the signing seed and the policy from memory, without waiting for other operations |
| `LockPayments` | Ends only the full session. It also cancels an unlock in progress. |
| `LockStaking` | Ends only the staking session and forgets its policy. It also cancels an unlock in progress. |
| `ChangePassword` | Rotates both encryption keys and locks the wallet |
| `Backup` | Writes an encrypted copy to a new file |
| `Close` | Locks the wallet and releases its file. Always call it. |

- `Mode` returns `Locked`, `Unlocked`, `StakingOnly` or `WatchOnly`. `Info` returns the public metadata.
- A full session and a staking one can be open at the same time, and each one ends on its own. `Mode` then returns `Unlocked`, and `Staking` reports the other one. Unlocking the wallet for a payment therefore does not stop an automatic producer.
- Queries never wait. They read an immutable copy of the state, while a synchronization reads the chain without holding the wallet. Signing, creating an address or `Lock` work during a synchronization, and what they change is kept.
- Show the recovery phrase privately, confirm an offline backup and never log it. The caller owns its password buffers.
- A metadata key remains in memory until `Close`, because balances and history need it. Go cannot guarantee the complete erasure of compiler, library or string copies.
- `Lock` prevents new signatures and makes an unlock in progress fail. An operation that has already passed its last session check can still finish.
- A session ends when either the monotonic clock or the wall clock reaches the limit, so it does not survive the sleep of the computer. The seed is cleared at the next use or when the timer fires.
- Creation and backup refuse to replace files. The adjacent `.lock` file can remain after `Close`. Do not open the same wallet through several links, and never copy a `Wallet` value.
- Old backups keep their original password. The recovery phrase restores only the keys. Keep backups for labels, stake grants, pending signatures, history and the highest allocated index.
- `ErrUncertain` means that the new file is in place, but a power loss could still restore the previous one. Memory and the visible file match, and a password change is already effective. No signature is returned. Fix the storage and call `Sync` to confirm the file. A signed payment remains in `PendingHistory` and can then be sent by its ID. After a creation or restoration, open the existing file instead of creating it again. After a backup, check the new file.
- An interrupted write can leave an encrypted `.glbwallet-*` file. The next `Open` of that wallet removes it. Files left by earlier versions must be removed by hand.
- Restoring an old backup can discard reservations of funds. Never sign with two copies of a wallet at the same time.

## Addresses

`NewAddress` derives and stores the next address and needs a full session. `SetAddress` changes the label and the archived state. Archived addresses still count in balances and recovery.

After `Restore`, unlock the wallet, call `Discover(lastIndex, gap)` and then `Sync`. The scan includes `lastIndex`, and a zero gap selects 100. `DiscoverContext` accepts a context, and an interrupted scan stores nothing. `Info().DiscoveryPending` stays true until a complete search with a synchronized node. It can miss a used address after a longer unused range. If you know the last index and no history service is available, generate the addresses with `NewAddress`. `CreationHeight` is informational.

## Synchronization and queries

The backend is trusted and is set when the wallet is created or opened. `Sync` checks the hashes of confirmed records, detects reorganizations and stores the updated history. It never runs in the background. Call it again if it returns `ErrBackend`, which can mean that the tip changed. If the backend also implements `PendingBackend`, `Sync` includes the transactions in the local mempool that affect the wallet. A mempool transaction whose total exceeds the maximum amount is ignored, because it can never be confirmed.

| Function | Result |
| --- | --- |
| `Balance(address)` | Balance of one address, or of the whole wallet with an empty string |
| `BalanceAt(ctx, address)` | The same balance with the tip that it belongs to |
| `HistoryStatus` | Height of the history, whether it is current and complete, and whether a discovery is pending |
| `HistoryPage(pending, offset, limit)` | A page of the history, or of the pending records, with its status |
| `Record(id)` | One stored record |
| `Categorize(record)` | `received`, `sent`, `internal`, `genesis_withdrawal`, `reward` or `stake`, and the amount to show |
| `History(offset, limit)` | Records with unconfirmed ones first, then by descending height |
| `PendingHistory(offset, limit)` | Pending transactions and unresolved local ones |
| `CachedHistory(offset, limit)` | Stored height and records, without contacting the backend |
| `Addresses` | Stored addresses with their labels and archived state |

`SyncContext` and `BalanceContext` accept a context for cancellation.

- The balance of the wallet is the sum of all its addresses, including the archived ones. `Total`, `Available`, `Locked` and `Immature` are exact at the tip of the balance, without indexes and without calling `Sync`. The other amounts depend on the stored history.
- In the balance of the whole wallet, `PendingIncoming` leaves out the payments between two owned addresses, because they are not new money.
- `Available`, `Locked` and `Immature` are separate confirmed amounts, and `Total` is their sum. `Spendable` subtracts active outgoing reservations, including fees. `PendingIncoming` is informational. Its senders may not have the funds, so never treat it as a received payment. It stops at the maximum amount instead of failing.
- A block releases the deposits that expire at its height before it applies its transactions. `Available` and `Spendable` do not include them yet, but transfers and stake authorizations can use them. They need a backend that fills `Account.NextBlock`.
- A record is `prepared`, `signed`, `pending`, `confirmed`, `expired`, `rejected`, `replaced` or `orphaned`.
- `replaced` also applies to a payment that can no longer be confirmed, because a later payment from the same address was confirmed and does not expire before it. Its reservation is released, and a reorganization restores it.
- If the later payment expires first, the node can accept the earlier one again after that height. Its reservation remains until confirmation or expiry. Do not repeat that payment as if it had failed. To avoid this case, give later payments the same or a later expiry.
- Payments from other senders are stored only while they are pending or confirmed. `Record.Raw` is empty in every record that this wallet did not create.
- A pruned node cannot rebuild missing history. Use a node with complete history and indexes for a full recovery. `Info().HistoryIncomplete` reports that the node had already discarded blocks that the wallet still had to read.
- `Record.Issuance` is the origin of a genesis withdrawal. The records of earlier versions do not have it.
- After the first scan, each `Sync` only reads the new blocks if the backend implements `RangeBackend`. It rewrites the encrypted file if the records changed. A new height alone is saved at most every 5 minutes, and when the wallet closes.
- The file is limited to 128 MiB, and synchronized history can use 112 MiB. The rest is reserved for signatures, addresses and password changes. `ErrFileSize` reports either limit. The current design is intended for wallets with a limited history.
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

- Every payment must be at least 0.0001 GLB, also after splitting it between sources. A smaller amount returns `ErrAmount`. An address needs that minimum plus the fee to send anything, so avoid leaving a smaller remainder.
- Choose a last eligible height a few blocks below the maximum, which is the tip height plus `MaxValidity`. A node that is one block behind rejects a payment with the maximum height and does not relay it. This also applies to genesis withdrawals.
- Preparing and signing a transfer needs a full session. Broadcasting a signed record does not.
- Automatic selection excludes archived addresses and recipients. An explicit `Source` can be an archived address.
- Prepared payment plans stay in memory and do not reserve funds. If the tip changes, prepare and review the plan again.
- Two transactions from the same source need different timestamps in seconds. `ErrTimestamp` means that the caller must wait for the next second.
- A successful broadcast means that the local mempool admitted the transaction. The host is responsible for relaying it: pass the `Raw` bytes of the record to `Node.BroadcastTransaction` of `galben.org/node`.
- Repeating a broadcast after the confirmation does not reject the record. Without the transaction index, the node returns `walletapi.ErrUndetermined` and the record keeps its status until the next synchronization.
- `PrepareFeeChange` creates a new version of a signed transfer with another fee. It keeps the recipients, timestamp and expiry. The mempool only accepts a replacement whose fee is at least 10% higher, rounded up, or the maximum fee, so the function returns `ErrFee` if the fee does not meet this rule against every signed version. It returns `ErrConflict` if the node cannot accept the payment now. All versions share the largest active reservation.
- Rejected transactions can still be valid on other nodes. Their reservations remain until confirmation or expiry.
- Check the history before retrying an uncertain broadcast or replacing an expired payment. The wallet does not choose fees or replace expired payments automatically.

`PrepareGenesisWithdrawal` takes an issuance ID, a payment to an owned address and the last eligible height. Submit the returned ID with `BroadcastGenesisWithdrawal`. The minimum of 0.0001 GLB also applies, and a smaller remainder in the issuance cannot be withdrawn later. These public requests have no signature or fee, do not guarantee that the funds remain available and work while the wallet is locked.

## Stake authorization

`AuthorizeStake` requires a full session and explicit human approval. For unattended operation, call `UnlockStaking` with a policy and expose only `AuthorizeAutomaticStake` to a trusted request handler. The policy sets the allowed producers, the source address, the maximum stake and fee, the minimum remaining balance and a future expiry.

- The request must match the network and the active parent.
- The wallet permits one distinct authorization per source, producer and parent. Retries with identical terms are allowed. Different producers can be authorized for the same parent. An authorization is forgotten when its parent is more than 2,016 blocks below the tip.
- The amount and fee must be covered by the funds of the source in the next block, minus its active outgoing reservations. A producer can therefore make a deposit in every block with the same funds.
- The result is a signed deposit for the producer. It is not submitted to the mempool.
- An expired policy prevents new signatures but cannot revoke signatures that were already delivered.

The host must enforce access control. The policy is application-level isolation.

## Errors

| Error | Meaning |
| --- | --- |
| `ErrInvalid` | Invalid input |
| `ErrAddress`, `ErrAmount`, `ErrFee`, `ErrMnemonic` | The input that is wrong. They also match `ErrInvalid`. |
| `ErrLocked` | The current mode does not permit the operation |
| `ErrAuth` | Wrong password or damaged file |
| `ErrNetwork` | The chain ID or genesis does not match |
| `ErrBusy` | The wallet is already open |
| `ErrBackend` | The backend is unavailable or the tip changed. Retry. |
| `ErrFunds` | Insufficient funds for the next block |
| `ErrTimestamp` | Wait for a later second |
| `ErrPolicy` | Stake authorization denied |
| `ErrRejected` | The node rejected the transaction |
| `ErrConflict` | Outdated plan or conflicting transaction |
| `ErrFileSize` | The change does not fit in the wallet file |
| `ErrUncertain` | The file was saved, but its durability is not confirmed |

## Version 1 interoperability

- **Recovery phrase.** Generate 256 bits of entropy and use the standard English BIP39 list, 24 words and an empty BIP39 passphrase. Do not change the default word list of the dependency while the process runs. The wallet password is independent.
- **Keys.** Derive each 32-byte child seed with HKDF-SHA-512. The input key material is the 64-byte BIP39 seed and the salt is the raw 32-byte chain ID. The info value is the ASCII text `GALBEN_WALLET_MLDSA87_V1` followed by the index as an eight-byte big-endian unsigned integer, starting at zero. Use the child seed to create the ML-DSA-87 key. This derivation is specific to Galben.
- **Storage.** Use Argon2id with 64 MiB, three passes, four lanes and a new 16-byte salt. Split the 64-byte output into a metadata key and a seed key. Each encrypted value uses XChaCha20-Poly1305 and starts with a new 24-byte nonce. The canonical JSON header is authenticated with the outer payload, and the inner seed authenticates the wallet ID. Only the version 1 profile is accepted.

Authentication does not detect the replacement of the complete file with an older copy.

`testdata/derivation-v1.json` contains public test vectors that are not safe for funds. They were calculated independently with Python cryptography and OpenSSL. The tests compare four child seeds and addresses, including an index above 32 bits.

## Build

This is a library, so `go build` only checks that it compiles:

```sh
go build ./...
go build -tags=testnet ./...
```

The host selects the network with the build tag of `galben.org/node`.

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

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
