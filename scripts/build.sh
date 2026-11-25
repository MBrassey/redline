#!/bin/sh
# Builds Redline for every platform into a vault and installs its launchers.
set -e
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
VAULT=${1:-$ROOT/vault}
OUT="$VAULT/runtime/bin"
mkdir -p "$OUT" "$VAULT/library/playbooks" "$VAULT/library/vehicle" "$VAULT/models"
cd "$ROOT"
for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do
  os=${t%/*}; arch=${t#*/}
  echo "build $t"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags='-s -w' -o "$OUT/redline-$os-$arch" ./cmd/redline
done
[ -f "$VAULT/runtime/compat/compat-linux-amd64.tar.gz" ] || sh scripts/compat.sh "$VAULT"
cp start.sh start.command "$VAULT/"
cp docs/redline-portable.md "$VAULT/README.md"
cp playbooks/*.md "$VAULT/library/playbooks/"
mkdir -p "$ROOT/dist"
rm -f "$ROOT/dist/redline"
cp "$OUT/redline-$(go env GOOS)-$(go env GOARCH)" "$ROOT/dist/redline"
mkdir -p "$ROOT/dist"; "$ROOT/dist/redline" index --vault "$VAULT"
