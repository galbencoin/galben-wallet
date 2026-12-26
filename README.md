# Galben Wallet

Go module `galben.org/wallet`. This is a library for a trusted host application. It contains no CLI, RPC server, network listener or miner transport. This first implementation requires compilation, integration testing and a security review before use with real funds.

## Local integration

Merge the three directories into the corresponding checkouts. All paths in the archive are additions. Keep the existing modules, go.mod files and sources in galben-node and galben-identity. The public package galben.org/node/walletapi can import galben.org/node/internal packages. The wallet imports only that public package. The optional ledger adapter is a separate package so that offline consumers do not import the ledger.

Use Go 1.27.4 and access to the Galben vanity modules. From galben-wallet run

```sh
sh verify-local.sh ../galben-node ../galben-libs/galben-identity
```

For three sibling repositories use `sh verify-local.sh`. The script creates a temporary Go workspace. It uses both local changes without requiring an unpublished release. It runs the default and testnet builds and vet. If go.work is already in use, add the three modules to that workspace instead. Use `go test -race ./...` on a supported platform as well.

## Release order

The public node package and seed constructor do not have published versions in this patch. The wallet go.mod initially obtains the node from the workspace. Publish the identity change first. After it is available through the vanity server, run the following in galben-node with IDENTITY_REV set to the published tag or commit.

```sh
export GOWORK=off
go get "galben.org/node/internal/identity@${IDENTITY_REV:?Set IDENTITY_REV}"
go mod tidy
go test ./walletapi/...
```

Publish the node change and updated module metadata. In galben-wallet set NODE_REV to that revision and run

```sh
export GOWORK=off
go get "galben.org/node/walletapi@${NODE_REV:?Set NODE_REV}"
go mod tidy
go test ./...
go test -tags=testnet ./...
go vet ./...
```

Commit the resulting go.mod and go.sum before publishing galben.org/wallet. Do not publish local replace directives.

## Integration example

```go
package example

import (
	"galben.org/node/walletapi/ledger"
	"galben.org/wallet"
)

func CreateWallet(node *ledger.Ledger, expected wallet.Network, path string, password []byte) (*wallet.Wallet, string, error) {
	backend := ledger.Adapter{Node: node}
	tip, err := backend.Tip()
	if err != nil {
		return nil, "", err
	}
	if tip.Network != expected {
		return nil, "", wallet.ErrNetwork
	}
	return wallet.Create(path, password, wallet.Config{
		Network: expected,
		Backend: backend,
		CreationHeight: tip.Height,
	})
}
```

Supply the expected binary chain ID and original genesis hash from trusted network configuration. Both must be nonzero. Use a separate file per network, for example personal.glbwallet. Addresses use the same display prefix on both networks. Verify the intended network before approving any payment.

## Lifecycle

- GenerateMnemonic returns a 24-word BIP39 recovery phrase without creating a wallet. Integrators may privately persist this phrase before calling Restore to avoid creating a wallet without a recoverable backup.
- Create returns a locked wallet and its recovery phrase once. Present the phrase privately, confirm an offline backup, and never log it. The caller owns its password buffers. Always call Close. The wallet pointer must never be copied.
- Open authenticates the password and decrypts metadata. Lock clears the in-memory signing seed and policy. A metadata key remains available until Close for history and balance operations. Go cannot guarantee complete erasure of compiler, library or string copies. Use a private directory on a local filesystem with reliable exclusive locking, hard links and atomic rename. Creation and Backup refuse to replace files. Do not open the same wallet through multiple links. The .lock file may remain after Close.
- Use Unlock(password, 0) for five minutes. Call Lock when finished. CreateWatchOnly stores a fixed list of unique public addresses. NewAddress needs a full session. SetAddress updates labels and archive state. Archived entries remain included in balances and recovery.
- ChangePassword rotates both encryption keys. Old backups still use their original password. Backup produces an encrypted snapshot. The phrase restores deterministic keys only. Keep backups for labels, grants, pending signatures, history and the highest allocated index. Restoring an old snapshot can roll back reservations. Never sign from two copies concurrently.
- Restore creates the first address. Unlock and call Discover(lastIndex, gap) followed by Sync. lastIndex is inclusive. Zero gap selects 100. A gap scan can miss a used index beyond a long unused range. With a known index and no history service, generate successive addresses with NewAddress. CreationHeight is informational.
- Backend is trusted and injected at creation or opening. Enable AddressIndex and TxIndex for the bundled adapter. Movements must report active chain entries only. PendingBackend is optional. Sync refreshes the local history and pending snapshot, verifies active hashes and detects reorgs. Retry if the tip changes. A pruned node cannot reconstruct missing history. Use an archival index during full recovery. Each Sync scans retained movements and rewrites the encrypted snapshot. The file limit is 128 MiB. This is intended for initial testing with bounded history.
- Balance("") aggregates unique addresses. Balance(address) reports one. Available, Locked and Immature are separate confirmed categories. Spendable deducts active outgoing reservations including fees. PendingIncoming is informational. Automatic selection excludes archived entries and recipients. Explicit sources can use archived addresses. Amounts use exact decimal strings via ParseAmount.

## Payments

Call Sync before preparing a payment and after each tip change. The caller chooses an absolute last eligible height and a fee per transaction. Review Plan.Parts and TotalFee before signing. Prepared payment plans are private to the wallet and held in memory. PrepareFeeChange preserves recipients, timestamp and validity. Signed versions share the largest active reservation. There is no automatic fee choice or automatic replacement after expiry.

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
		Payments: []wallet.Payment{{Address: recipient, Amount: amount}},
		Fee: cost,
		ValidUntilHeight: until,
	})
}
```

After explicit user approval, call SignTransfer(plan) and BroadcastTransfer(record.ID) for each signed part. Submission is independent, so payments can confirm partially. A stale plan must be prepared and reviewed again. A successful ledger submission means local mempool admission. The host handles gossip. Inspect History(offset, limit) before retrying an ambiguous submission. Rejected signed bytes may still be valid elsewhere, so reservations persist until confirmation or expiry. Check chain history for confirmation before replacing an expired payment. Sync is explicit, never a background service.

PrepareGenesisWithdrawal takes an issuance ID, a payment to an owned address and the last eligible height. Use BroadcastGenesisWithdrawal with the returned ID. These public requests have no signature, fee or guarantee of availability. They are allowed even while locked.

## Stake authorization

AuthorizeStake requires a full session and explicit human approval. For unattended operation call UnlockStaking with an enabled policy, producer whitelist, source, stake and fee caps, minimum remaining balance and future expiry. Expose only AuthorizeAutomaticStake to a trusted request handler. The request must match the configured network and active parent. The wallet permits one distinct authorization per source, producer and parent, with retries of identical terms. Different producers can be authorized against the same parent. The wallet conservatively uses spendable funds. Sending a deposit to a producer does not submit it to the mempool. Policy expiry prevents new signatures and cannot revoke previously released bytes. Enforce access control in the host. This is application-level isolation.

## Version 1 interoperability

- Generate 256 random entropy bits and use the standard English BIP-39 list, 24 words, empty BIP-39 passphrase. Keep the dependency's default English word list unchanged throughout the process. The local password is independent.
- Derive each 32-byte child seed with HKDF-SHA-512. Input key material is the 64-byte BIP-39 seed. Salt is the raw 32-byte chain ID. Info is ASCII GALBEN_WALLET_MLDSA87_V1 followed immediately by the eight-byte big-endian unsigned index starting at zero. Pass that child seed to CIRCL ML-DSA-87. The node identity module supplies address encoding and signing. This derivation is Galben-specific.
- testdata/derivation-v1.json contains public, unsafe-for-funds fixtures computed independently with Python cryptography and OpenSSL. The test compares four child seeds and addresses, including an index above 32 bits.
- Storage uses Argon2id with 64 MiB, three passes, four lanes and a fresh 16-byte salt. Split the 64-byte output into separate metadata and seed keys. Each encrypted value uses XChaCha20-Poly1305 with a fresh 24-byte nonce prefix. The canonical JSON header is authenticated for the outer payload. The inner seed authenticates the wallet ID. Only the version 1 profile is accepted. Authenticated files do not prevent rollback of a complete prior file.
