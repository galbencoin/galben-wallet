#!/bin/sh
# Usage: sh verify-local.sh [node directory] [identity directory]
set -eu
# Resolve the three checkouts before changing the directory.
cd "$(dirname "$0")"
wallet=$(pwd -P)
node=$(cd "${1:-../galben-node}" && pwd -P)
identity=$(cd "${2:-../galben-identity}" && pwd -P)
# Fail early if a path does not contain the expected module.
test -f "$identity/seed.go"
test -f "$node/walletapi/api.go"
# The temporary workspace is always removed, even after a failure.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
unset GOWORK
go work init "$wallet" "$node" "$identity"
export GOWORK="$tmp/go.work"
cd "$wallet"
# Run the default and testnet profiles, and then the static checks.
go test -count=1 galben.org/node/internal/identity galben.org/node/walletapi/... ./...
go test -count=1 -tags=testnet galben.org/node/walletapi/... ./...
go vet ./...
