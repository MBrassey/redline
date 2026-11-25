#!/bin/bash
# Turns a USB drive into a Redline drive: Ventoy boots any ISO in os/ on a bare
# machine, and the same exFAT partition holds the vault for machines with an OS.
# THIS ERASES THE WHOLE TARGET DRIVE.
set -euo pipefail
DEV=${1:?usage: make-drive.sh /dev/sdX [vault-path]}
VAULT=${2:-$(dirname "$0")/../vault}
[ -b "$DEV" ] || { echo "$DEV is not a block device"; exit 1; }
[ "$(lsblk -dno RM "$DEV")" = 1 ] || [ "$(lsblk -dno TRAN "$DEV")" = usb ] || { echo "$DEV is not removable/USB. Refusing."; exit 1; }
if lsblk -no MOUNTPOINT "$DEV" | grep -q .; then echo "$DEV is mounted. Unmount it first. Refusing."; exit 1; fi
NEED=$(du -sb --exclude='*.partial' --exclude=osm "$VAULT" | cut -f1)
HAVE=$(lsblk -bdno SIZE "$DEV")
[ "$NEED" -lt $((HAVE - (1<<30))) ] || { echo "Vault ($NEED bytes) does not fit on $DEV ($HAVE bytes)"; exit 1; }
lsblk -o NAME,SIZE,MODEL,TRAN "$DEV"
read -rp "Erase everything on $DEV? Type the device name to confirm: " ans
[ "$ans" = "$DEV" ] || { echo "Cancelled."; exit 1; }
T=$(mktemp -d)
tar xzf "$VAULT"/runtime/tools/ventoy-*-linux.tar.gz -C "$T"
(cd "$T"/ventoy-* && sudo sh Ventoy2Disk.sh -I -g "$DEV")
sleep 3; sudo partprobe "$DEV" || true
M=$(mktemp -d)
sudo mount -o uid="$(id -u)",gid="$(id -g)" "${DEV}1" "$M" 2>/dev/null || sudo mount -o uid="$(id -u)",gid="$(id -g)" "${DEV}p1" "$M"
rsync -rtv --no-links --modify-window=2 --exclude='*.partial' --exclude='*.log' --exclude='maps/osm' --exclude=SHA256SUMS "$VAULT/" "$M/"
grep -v '  maps/osm/' "$VAULT/SHA256SUMS" > "$M/SHA256SUMS"
sudo umount "$M"
sync
echo "Done. Plug in anywhere: run start.sh or start.bat, or boot from the drive for the ISOs."
