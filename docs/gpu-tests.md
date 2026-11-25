# GPU tests

Real runs on AWS GPU instances, October 2026. Stock Ubuntu, no preinstalled AI stack, NVIDIA driver from the catalog's `.run`, llama.cpp b12018. Speeds are llama-server's own `predicted_per_second`, the median of three 256-token answers. Memory is `nvidia-smi` while loaded.

## Results

"Old" is `redline hw` on that machine before these tests. "New" is the current formula: printed by `redline hw` on the L4, and worked out from each machine's detected values for the others. The final build ran only on the L4. The T4 ran the llama-server fitter change, and the A10G and H100 ran earlier builds, but their measured numbers do not depend on the later estimate changes.

| Instance | GPU | Driver | OS | Model | Offload | Card memory (MiB) | Measured tok/s | Old est | New est |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| g4dn.xlarge | T4 16 GB | 615.78.08 | 22.04, 24.04 | Qwen 3.5 4B | full | 3403 | 60.7 | 63.9 | 65.4 |
| | | | | Gemma 4 12B | full | 9097 | 24.7 | 24.6 | 25.2 |
| | | | | Qwen 3.6 35B-A3B | partial, fitter | 13933 | 22.7 | 5.7 | 27.2 |
| | | | | Gemma 4 31B | partial, fitter | 13681 | 1.4 | 2.3 (crashed) | 1.5 |
| g6.xlarge | L4 24 GB | 615.78.08 | 24.04 | Qwen 3.5 4B | full | 3508 | 73.6 | 88.5 | 77.4 |
| | | | | Gemma 4 12B | full | 9202 | 31.9 | 34.1 | 29.8 |
| | | | | Qwen 3.6 35B-A3B | partial, fitter | 21666 | 61.4 | 21.1 | 49.6 |
| g5.12xlarge | 4x A10G 24 GB | 615.78.08 | 24.04 | Qwen 3.5 4B | full, 4 cards | 1231/1099/1097/1533 | 120.1 | 353.9 | 117 |
| | | | | Gemma 4 12B | full, 4 cards | 2775/2485/2485/2933 | 56.1 | 136.2 | 45.1 |
| | | | | Qwen 3.6 35B-A3B | full, 4 cards | 6321/5821/5773/5809 | 109.7 | 161.6 | 92.2 |
| p5.4xlarge | H100 80 GB | 615.78.08 | 24.04 | Qwen 3.5 4B | full | 3876 | 252.5 | 276.2 | 292 |
| | | | | Gemma 4 12B | full | 9559 | 142.6 | 106.3 | 112 |
| | | | | Qwen 3.6 35B-A3B | full | 23421 | 213.3 | 126.1 | 230 |

`auto` chose Qwen 3.6 35B-A3B on every card once the three models were installed. With the old estimate the T4 chose Gemma 12B, because 35B-A3B fell below the 6 tok/s floor.

The A10G new estimates run 3 to 20% low and H100 runs up to 21% either way. Everything else is within 20%.

The H100 card memory figures for 4B and 12B are the increase over the models already loaded. The rest are that model alone.

## More cards add room, not speed

Same A10Gs, same models, llama-server directly with `CUDA_VISIBLE_DEVICES`.

| Model | 1 card | 2 cards | 4 cards |
| --- | --- | --- | --- |
| Gemma 4 12B | 56.4 | 56.4 | 56.1 |
| Qwen 3.5 4B | 121.7 | not run | 120.1 |
| Qwen 3.6 35B-A3B | does not fit | 110.5 | 109.7 |

Layers are pipelined, so a token crosses one card after another. `--tensor-split` works and memory lands on every card, but the old formula summed cards and overestimated speed by up to 3x.

## Calibration

Tok/s times active GB gives the usable bandwidth of a card. The figure is the mean of Qwen 4B and Gemma 12B.

| GPU | Memory | Power limit | Measured GB/s | `cardBW` |
| --- | --- | --- | --- | --- |
| T4 | 15 GB | 70 W | 170 | 179 |
| L4 | 22.5 GB | 72 W | 214 | 212 |
| A10G | 22.5 GB | 300 W | 367 | 321 |
| H100 | 79.6 GB | 700 W | 853 | 800 |

`cardBW` is `sqrt((40 + 9*VRAM) * (110 + 1.05*Watts))`, falling back to `40 + 9*VRAM` where the driver reports no power limit. Memory alone could not separate an L4 from an A10G, which hold the same 24 GB and differ by 1.7x. With only four cards, the power term is a fit rather than a law, and old consumer cards are untested.

Partial offload has fewer samples. Dense models use `0.6 * CPU estimate`, from one model on one card. MoE models use `cardBW / active * frac`.

`catalog/models.json` sets `active_gb` to 6.0 for Qwen 3.6 35B-A3B. On every GPU it behaved like about 3.5, so `moeActive` corrects it in the router. The correction is applied to every MoE model, though only this one was measured.

## NVIDIA drivers

The CUDA 13.4 build needs a CUDA 13 driver. Tested on a T4.

| Driver | CUDA | Kernel 6.8 (22.04) | Kernel 7.0 (24.04) | CUDA build |
| --- | --- | --- | --- | --- |
| 615.78.08 | 13.4 | builds | builds | works |
| 595.104.02 | 13.2 | builds | not tried | sees the card |
| 570.211.01 | 12.8 | builds | not tried | `driver version is insufficient` |
| 550.163.01 | 12.4 | builds | fails to compile | `driver version is insufficient` |

An old driver now falls back to the CPU and says why. On 550 that gave 4.3 tok/s on Qwen 3.5 4B, while the Vulkan build reached 49.8 on the same card. A card whose last driver predates CUDA 13 should use Vulkan, which `up` does not yet do.

The Vulkan build also ran Gemma 12B on a T4 at 20.5 tok/s, against 24.7 on CUDA.

## Installing a driver by hand

All of these came up on stock images.

- The `.run` needs a compiler and kernel headers: `build-essential` and `linux-headers-$(uname -r)`.
- The compiler must match the kernel's. Ubuntu 22.04 ships gcc-11 for a gcc-12 kernel, and the build fails on `-ftrivial-auto-var-init=zero`. Install `gcc-12` and pass `CC=gcc-12`.
- Nouveau binds the A10G at boot and the installer refuses to continue. Run `modprobe -r nouveau`, or reboot once, since the installer leaves a blacklist behind. The L4 and T4 did not need this.

## Bugs found

| Bug | Effect | Fix |
| --- | --- | --- |
| The CUDA runtime unpacked to its own folder | `libggml-cuda.so` could not load. llama-server stayed on the CPU, 0 MiB on the card, while Redline reported GPU | `gather` moves it beside the server, and repairs old caches |
| No check that offload was real | Any GPU failure looked healthy | `checkGPUs` asks `--list-devices` before planning |
| RAM and VRAM shared one budget | A model loaded beside others on a full card, ran out of memory, and fell to CPU: 3.4 tok/s against 31.8 | `victims` budgets cards separately |
| Layer count was a guess | Gemma 31B overflowed a T4 at load, and 35B-A3B left card memory unused | Partial offload leaves `-ngl` unset for llama-server's fitter: 2x to 2.3x on 35B-A3B |
| CPU retry ignored model size | The OOM killer took llama-server on a 15 GB machine | Retry only if the model fits in RAM |
| `stop` called `Wait` twice | The next model could start before the card memory was free | Waits on a `done` channel |
| A crashed instance stayed registered | Requests kept going to a dead port | `Ensure` reloads it |
| `gpuBW` summed cards and used memory alone | Estimates up to 3x high | See Calibration |
| CUDA numbers cards fastest first | Unequal cards could get the wrong `--tensor-split` share | `CUDA_DEVICE_ORDER=PCI_BUS_ID` |
| An NVIDIA card beside AMD or Intel counted toward VRAM | Plans for memory CUDA cannot reach | `usable` keeps one vendor. Not exercised on AWS |

## Not tested

- **AMD Radeon V520.** `g4ad.xlarge` is not offered in any US region, despite stale Spot prices. Vulkan was tested on a T4 only, so AMD on AWS remains unproven.
- **Blackwell.** `p6-b200.48xlarge` is offered in us-east-1, us-east-2, and us-west-2, and `p6-b300.48xlarge` in us-east-1 and us-west-2. `p6e-gb200.36xlarge` is offered in none of them. All are outside this budget.
- **NVLink.** `p5.48xlarge` costs over $20 an hour, so `hw-nv-fabric` and NVSwitch systems are untested.
- **Multi-card partial offload.** It needs a model over 80 GB. The fitter path was tested on one card.
- **Unequal cards.** AWS has no mixed instance.
- **Drivers below CUDA 12.4.** The 470 driver was not tried.

## Cost

About $2.70 for seven Spot instances over 2.9 instance-hours, including storage. AWS reclaimed one T4 mid-run, and g6 and g5 had no Spot capacity in several zones, so `launch.sh` is worth retrying in another region.

## Run it again

```sh
export REDLINE_AWS_WORK=/some/scratch/dir
CGO_ENABLED=0 go build -o /some/scratch/dir/redline ./cmd/redline
scripts/aws/launch.sh g6.xlarge us-east-1          # prints id, address, region
scripts/aws/run.sh <address> /some/scratch/dir/redline 615.78.08 g6
scripts/aws/teardown.sh                            # terminates, deletes, prints spend
```

`launch.sh` takes `22.04` as a third argument. It refuses a third instance, and each instance shuts itself down after 90 minutes, even across reboots. `rerun.sh` repeats a measurement with a new binary. `on-instance.sh split` compares card counts. Set `FULL_PUSH=1` for `push.sh` to copy the llama archives rather than fetching them on the instance and checking them against `SHA256SUMS`.
