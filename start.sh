#!/bin/sh
# One step: sh start.sh  (from the drive, on any Linux or macOS machine)
#   --install   copy the whole vault to ~/REDLINE and add a launcher
#   --lan       let phones and other devices on the network connect
set -e
HERE=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
OS=$(uname -s | tr A-Z a-z)
case $(uname -m) in x86_64|amd64) ARCH=amd64;; aarch64|arm64) ARCH=arm64;; *) echo "Unsupported CPU: $(uname -m)"; exit 1;; esac

if [ "$1" = "--install" ]; then
  DEST="$HOME/REDLINE"
  echo "Copying to $DEST. This can take a long time."
  mkdir -p "$DEST"
  if command -v rsync >/dev/null; then rsync -a --progress "$HERE/" "$DEST/"; else cp -a "$HERE/." "$DEST/"; fi
  if [ "$OS" = linux ]; then
    mkdir -p "$HOME/.local/share/applications"
    printf '[Desktop Entry]\nType=Application\nName=Redline\nExec=sh %s/start.sh\nTerminal=true\n' "$DEST" > "$HOME/.local/share/applications/redline.desktop"
  fi
  exec sh "$DEST/start.sh"
fi

# exFAT has no execute bit and removable media is often noexec, so run a local copy.
CACHE="${XDG_CACHE_HOME:-$HOME/.cache}/redline"
[ "$OS" = darwin ] && CACHE="$HOME/Library/Caches/redline"
mkdir -p "$CACHE"
BIN="$CACHE/redline"
rm -f "$BIN"
cp "$HERE/runtime/bin/redline-$OS-$ARCH" "$BIN"
chmod +x "$BIN"
[ "$OS" = darwin ] && xattr -d com.apple.quarantine "$BIN" 2>/dev/null || true
exec "$BIN" up --vault "$HERE" "$@"
