#!/bin/bash
# Runs on the test instance: the steps a survivor would take on a bare Ubuntu box.
#   on-instance.sh prep | driver <version> | fetch | up | bench [models] | down
set -uo pipefail
V=$HOME/vault
OUT=$HOME/out
BIN=$V/runtime/bin/redline-linux-amd64
MODELS=${REDLINE_MODELS:-model-qwen3.5-4b,model-gemma-4-12b,model-qwen3.6-35b-a3b}
mkdir -p "$OUT" "$V/models"

case $1 in
prep)
  sudo apt-get update -qq
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq build-essential "linux-headers-$(uname -r)" \
    mesa-vulkan-drivers vulkan-tools pciutils
  # Only some kernels split amdgpu into this package, and only g4ad wants it.
  sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "linux-modules-extra-$(uname -r)" 2>/dev/null
  lspci -nn | grep -iE 'vga|3d|display' | tee "$OUT/lspci.txt"
  ;;
driver)
  # Same file as catalog/content.json hw-nv-*, fetched directly.
  f=NVIDIA-Linux-x86_64-$2.run
  [ -f "$HOME/$f" ] || curl -fsSL -o "$HOME/$f" "https://download.nvidia.com/XFree86/Linux-x86_64/$2/$f"
  # Cards older than Ada boot on nouveau, which blocks the installer. A reboot
  # after its blacklist works too; unloading saves the wait.
  lsmod | grep -q '^nouveau' && sudo modprobe -r nouveau
  # The module must build with the kernel's own compiler; 22.04 ships gcc-11 for a gcc-12 kernel.
  cc=$(grep -oE 'gcc-[0-9]+' /proc/version | head -1)
  [ -n "$cc" ] && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq "$cc" 2>/dev/null
  sudo env ${cc:+CC=$cc} sh "$HOME/$f" --silent --no-questions --ui=none ${3:+--kernel-module-type=$3} >"$OUT/driver-$2.log" 2>&1
  rc=$?
  sudo cp /var/log/nvidia-installer.log "$OUT/nvidia-installer-$2.log" 2>/dev/null
  sudo chown "$USER" "$OUT"/* 2>/dev/null
  nvidia-smi | tee "$OUT/nvidia-smi-$2.txt"
  exit $rc
  ;;
fetch)
  # The model sizes are the catalog's; the budget only has to clear them.
  "$BIN" fetch --only "rt-linux-cpu,rt-linux-vulkan,rt-linux-cuda,$MODELS" --vault "$V" --budget 200GB 2>&1 | tail -25
  (cd "$V" && sha256sum -c runtime.sums) || exit 1
  ;;
up)
  nohup "$BIN" up --no-browser --vault "$V" >"$OUT/up.log" 2>&1 &
  for _ in $(seq 60); do curl -fs -o /dev/null http://127.0.0.1:8088/v1/models && exit 0; sleep 1; done
  echo "redline did not come up"; tail -20 "$OUT/up.log"; exit 1
  ;;
bench)
  shift
  python3 "$HOME/bench.py" "$@" | tee -a "$OUT/bench.jsonl"
  cp /tmp/redline-*.log "$OUT/" 2>/dev/null
  ;;
split)
  # llama-server directly on 1, 2 and 4 cards, to measure what more cards buy.
  # split <gguf> <ctx> <threads> <card lists...>
  shift
  gguf=$1 ctx=$2 t=$3; shift 3
  srv=$(find "$HOME/.cache/redline/llama-linux-amd64-cuda" -name llama-server)
  dir=$(dirname "$srv")
  for cards in "$@"; do
    CUDA_DEVICE_ORDER=PCI_BUS_ID CUDA_VISIBLE_DEVICES=$cards LD_LIBRARY_PATH=$dir nohup "$srv" -m "$gguf" \
      --host 127.0.0.1 --port 18200 -c "$ctx" -t "$t" -ngl 999 --jinja --no-webui >"$OUT/split.log" 2>&1 &
    pid=$!
    for _ in $(seq 240); do curl -fs -o /dev/null http://127.0.0.1:18200/health && break; sleep 1; done
    REDLINE_URL=http://127.0.0.1:18200/v1/chat/completions python3 "$HOME/bench.py" "cards=$cards $(basename "$gguf")" |
      tee -a "$OUT/split.jsonl"
    kill -9 "$pid"; wait "$pid" 2>/dev/null
    sleep 2
  done
  ;;
down)
  p=$(pidof redline-linux-amd64) && kill $p
  sleep 3
  p=$(pidof llama-server) && kill -9 $p
  exit 0
  ;;
esac
