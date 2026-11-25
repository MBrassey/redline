#!/bin/sh
# Waits for a running fetch, then rebuilds the indexes over everything it added.
cd "$(dirname "$0")/.."
while pgrep -x redline | while read -r p; do tr '\0' ' ' < /proc/$p/cmdline; echo; done | grep -q ' fetch '; do
  python3 -c 'import time; time.sleep(60)'
done
./dist/redline index --vault vault && ./dist/redline places --vault vault
