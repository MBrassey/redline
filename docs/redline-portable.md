# Redline

An offline survival and rebuild system that fits on one drive. It starts on almost any computer, sizes itself to the hardware, and answers from a library you can check.

## Start it

| Machine | Do this |
| --- | --- |
| Linux or macOS | `sh start.sh` from the drive |
| No operating system | Boot from the drive, choose an ISO in `os/`, then run `sh start.sh` |
| Keep it on the computer | `sh start.sh --install` |
| Family phones and tablets | `sh start.sh --lan`, then open the printed address |

Nothing needs to be installed first. Open <http://127.0.0.1:8088> if a browser does not appear.

## Layers

Each layer works when the one above it fails.

1. **Ask.** Finds the evidence, then a local model answers with numbered citations.
2. **Search.** Sources appear before the model runs, so they survive a model failure.
3. **Library.** Every collection opens in a normal reader, no AI needed.
4. **Plain files.** The PDFs in `library/` and ISOs in `os/` open with anything.

The Map tab uses no AI: address and place search, contours, bearings, position fixes from compass bearings, sun bearing, and nearest parts, water, fuel, and medical sites. Set your position by tapping the map; it does not use GPS.

## The router

Redline exposes an OpenAI-compatible API at `http://127.0.0.1:8088/v1`.

| Model name | Behavior |
| --- | --- |
| `auto` | Best installed model that fits and stays responsive |
| `auto:fast` | Favors speed |
| `auto:deep` | Accepts a slow, careful answer and turns on model thinking |
| A model id | That exact model |

On startup Redline measures CPU cores, memory bandwidth, RAM, and GPUs. NVIDIA uses CUDA across all cards, AMD and Intel use Vulkan, Apple uses Metal, and everything else uses the CPU. Each question is classified as general, code, medical, or vision, then sent to the highest-scoring model that fits. If a GPU backend fails, it falls back to the CPU. Run `redline hw` to see the decision for the current machine.

Every model has an uncensored build (id ending `-abl`, abliterated by huihui-ai) with its refusals removed. Removing refusals costs some models accuracy, so `auto` picks the uncensored build only where `eval/` measured it as accurate as stock: Qwen 3.6 27B and 35B-A3B. Smaller builds invented figures and gave unsafe answers more often, Qwen 3.5 4B most of all, so they rank below stock. Stock models can refuse sensitive questions even under a prompt that forbids it. To use an uncensored build on smaller hardware, ask for it by id and check its answers against the cited pages. Answers outside code cite the library and say so when it has no answer, because that rule prevents wrong doses and torques, not topics.

Add a model by putting its files in `models/<id>/`. The catalog is `catalog/models.json`.

## Limits

- **No guarantee.** Models make mistakes and the library has gaps. For a dose, a wild plant, or a load-bearing structure, open the cited source and check it.
- **Yukon service manual.** Only the owner's manual and NHTSA records are included. Factory service information is sold by GM, so buy it, put the PDFs in `library/vehicle/`, and run `redline index`.
- **Addresses.** These come from OpenStreetMap, which has gaps in rural areas.
- **Server hardware.** Linux drivers and firmware cover most hardware. Vendor BMC firmware and some server manuals are behind support portals.
- **Paper and spares.** Print the shelter, water, and first aid sections. Keep a second drive in a metal box, and run `redline verify` a few times a year.
- **Solar power.** A laptop needs a way to charge. Plan for it.

## Building a vault

Requires Go and an internet connection.

```sh
sh scripts/build.sh vault            # all platforms, launchers, playbooks, index
dist/redline fetch --vault vault --budget 1TB --dry-run
dist/redline fetch --vault vault --budget 1TB
dist/redline places --vault vault    # builds the address and facility database
dist/redline index --vault vault     # re-run after adding PDFs (needs pdftotext)
dist/redline verify --vault vault
sudo scripts/make-drive.sh /dev/sdX  # ERASES the drive
```

| Drive | Contents |
| --- | --- |
| 256 GB | Models to 35B-A3B, maps, survival and medical library, Wikipedia without images |
| 512 GB | Adds operating systems, drivers, source code, and Wikipedia with images |
| 1 TB | Adds Stack Overflow, Project Gutenberg, and larger models |
| 2 TB | Adds GLM 5.3 Flash |

Downloads resume and are checked before they enter the vault. `redline fetch` re-run later only collects what is missing.

On machines that refuse to boot the drive, turn off Secure Boot in firmware settings.

Use a USB SSD rather than a typical thumb drive. Slow flash makes model loads take minutes and can overheat during long sessions.
