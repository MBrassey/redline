#!/bin/sh
# Packs a C runtime and loader so llama-server runs on hosts that lack its
# libraries or have an older glibc: rescue systems, minimal servers, old distros.
# The list comes from the linker itself, so it tracks whatever the binary needs.
set -e
VAULT=${1:-vault}
mkdir -p "$VAULT/runtime/compat"
ABS=$(CDPATH= cd -- "$VAULT" && pwd)
docker run --rm -v "$ABS/runtime:/rt" ubuntu:26.04 sh -c '
  set -e
  apt-get update -qq >/dev/null
  apt-get install -y -qq libgomp1 libstdc++6 libssl3t64 >/dev/null
  mkdir -p /tmp/x /tmp/c
  tar xzf /rt/llama/llama-*-bin-ubuntu-x64.tar.gz -C /tmp/x
  D=$(dirname "$(find /tmp/x -name llama-server)")
  cp -L /lib64/ld-linux-x86-64.so.2 /tmp/c/
  for f in "$D"/llama-server "$D"/*.so; do
    LD_LIBRARY_PATH=$D ldd "$f" 2>/dev/null | awk "/=> \// {print \$3}"
  done | sort -u | grep -v "^/tmp/x" | while read -r l; do cp -L "$l" /tmp/c/; done
  tar czf /rt/compat/compat-linux-amd64.tar.gz -C /tmp/c .
  ls /tmp/c
'
