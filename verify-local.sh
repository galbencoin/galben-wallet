#!/bin/sh
# Usage: sh verify-local.sh [node directory] [identity directory]
set -eu
cd "$(dirname "$0")"
wallet=$(pwd -P)
node=$(cd "${1:-../galben-node}" && pwd -P)
identity=$(cd "${2:-../galben-identity}" && pwd -P)
test -f "$identity/seed.go"
test -f "$node/walletapi/api.go"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
unset GOWORK
go work init "$wallet" "$node" "$identity"
export GOWORK="$tmp/go.work"
cd "$wallet"
go test -count=1 galben.org/node/internal/identity galben.org/node/walletapi/... ./...
go test -count=1 -tags=testnet galben.org/node/walletapi/... ./...
go vet ./...
