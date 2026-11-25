#!/bin/bash
# One full pass on a launched instance: driver, models, route, measure, collect.
#   run.sh <host> <redline-binary> <nvidia-driver-version|none> [name]
set -uo pipefail
. "$(dirname "$0")/env.sh"
HOST=$1 BIN=$2 DRIVER=$3 NAME=${4:-$HOST}
HERE=$(dirname "$0")
OUT=$WORK/results/$NAME
mkdir -p "$OUT"
r() { $SSH ubuntu@"$HOST" "$@"; }
step() { echo "=== $1 $(date +%T)"; }
for _ in $(seq 40); do r true 2>/dev/null && break; sleep 5; done
step push;   "$HERE/push.sh" "$HOST" "$BIN" || exit 1
step prep;   r ./on-instance.sh prep 2>&1 | tail -4
step hw-before-driver
r 'vault/runtime/bin/redline-linux-amd64 hw --vault vault' | tee "$OUT/hw-before-driver.txt"
if [ "$DRIVER" != none ]; then
  step driver; r ./on-instance.sh driver "$DRIVER" 2>&1 | tail -16
fi
step fetch;  r ./on-instance.sh fetch
step hw;     r 'vault/runtime/bin/redline-linux-amd64 hw --vault vault' | tee "$OUT/hw.txt"
step up;     r ./on-instance.sh up
step bench;  r ./on-instance.sh bench
step collect
r ./on-instance.sh down
r 'tar czf - out' | tar xzf - -C "$OUT"
echo "=== done $(date +%T)"
