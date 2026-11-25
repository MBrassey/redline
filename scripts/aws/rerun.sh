#!/bin/bash
# Repeats the measurement on a prepared instance with a new binary.
#   rerun.sh <host> <redline-binary> <name> [bench args]
set -uo pipefail
. "$(dirname "$0")/env.sh"
HOST=$1 BIN=$2 NAME=$3; shift 3
HERE=$(dirname "$0")
OUT=$WORK/results/$NAME
mkdir -p "$OUT"
r() { $SSH -n ubuntu@"$HOST" "$@"; }
r ./on-instance.sh down
r 'rm -f vault/runtime/bin/redline-linux-amd64 out/bench.jsonl /tmp/redline-*.log ~/.cache/redline/speed.json'
$SCP "$BIN" ubuntu@"$HOST":vault/runtime/bin/redline-linux-amd64
$SCP "$HERE/on-instance.sh" "$HERE/bench.py" ubuntu@"$HOST":
r 'chmod +x vault/runtime/bin/redline-linux-amd64 on-instance.sh'
r 'vault/runtime/bin/redline-linux-amd64 hw --vault vault' | tee "$OUT/hw.txt"
r ./on-instance.sh up
r "./on-instance.sh bench $*"
r ./on-instance.sh down
r 'tar czf - out' | tar xzf - -C "$OUT"
