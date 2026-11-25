#!/bin/sh
# Starts Redline inside the nomad_redline container.
# The playbooks baked into the image are copied into the vault on every start,
# so an image update brings the current Boise, vegan and vehicle playbooks with
# it. The library is re-indexed when the index is missing or the playbooks changed.
set -e
VAULT=${REDLINE_VAULT:-/vault}
mkdir -p "$VAULT/library/playbooks" "$VAULT/models" "$VAULT/zim" "$VAULT/maps"
cp /opt/redline/playbooks/*.md "$VAULT/library/playbooks/"
SUM=$(cat /opt/redline/playbooks/*.md | sha256sum | cut -d' ' -f1)
if [ ! -f "$VAULT/library.db" ] || [ "$(cat "$VAULT/.playbooks.sha256" 2>/dev/null)" != "$SUM" ]; then
  echo "Building the library index (a large library takes a while; Kiwix and the map work meanwhile once it finishes)"
  if redline index --vault "$VAULT"; then echo "$SUM" > "$VAULT/.playbooks.sha256"; else echo "index failed; Ask falls back to Kiwix search"; fi
fi
exec redline up --vault "$VAULT" --port 8088 --lan --no-browser "$@"
