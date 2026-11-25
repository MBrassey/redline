#!/bin/bash
# Copies the Linux binary and the runtime bits a vault carries to the instance.
#   push.sh <host> <redline-binary> [vault]
set -euo pipefail
. "$(dirname "$0")/env.sh"
HOST=$1 BIN=$2 VAULT=${3:-$(dirname "$0")/../../vault}
HERE=$(dirname "$0")
L=$VAULT/runtime/llama
$SSH ubuntu@"$HOST" 'mkdir -p vault/runtime/bin vault/runtime/llama vault/runtime/compat'
$SCP "$BIN" ubuntu@"$HOST":vault/runtime/bin/redline-linux-amd64
$SCP "$HERE/on-instance.sh" "$HERE/bench.py" ubuntu@"$HOST":
$SSH ubuntu@"$HOST" 'chmod +x vault/runtime/bin/redline-linux-amd64 on-instance.sh'
rsync -a -e "$SSH" "$VAULT"/runtime/compat/ ubuntu@"$HOST":vault/runtime/compat/
# The archives are 660 MB. On a slow uplink the instance fetches the same files
# and on-instance.sh checks them against the vault's hashes. FULL_PUSH=1 copies.
grep -E 'runtime/llama/(cudart-)?llama-.*ubuntu-(x64|vulkan-x64|cuda-13.4-x64)\.tar\.gz$' "$VAULT/SHA256SUMS" >"$WORK/runtime.sums"
$SCP "$WORK/runtime.sums" ubuntu@"$HOST":vault/runtime.sums
if [ "${FULL_PUSH:-0}" = 1 ]; then
  rsync -a --partial -e "$SSH" "$L"/llama-*-bin-ubuntu-x64.tar.gz "$L"/llama-*-bin-ubuntu-cuda-13.4-x64.tar.gz \
    "$L"/llama-*-bin-ubuntu-vulkan-x64.tar.gz "$L"/cudart-llama-*-bin-ubuntu-cuda-13.4-x64.tar.gz \
    ubuntu@"$HOST":vault/runtime/llama/
fi
