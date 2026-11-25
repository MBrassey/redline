# Redline

**An extended fork of [Project NOMAD](https://github.com/Crosstalk-Solutions/project-nomad), built for a family in Boise, Idaho.**

Project NOMAD provides the base: Command Center, information library, education, maps, notes, data tools, app catalog, and updates. Redline adds a hardware-sized local AI router, answers with page citations from a survival library, map field tools, a curated download catalog, and a portable mode that boots from a drive with no install. It also adds playbooks for Boise, a vegan household, a 2022 GMC Yukon XL Denali, and a 2027 Toyota GR86 Premium.

Upstream NOMAD's own documentation still applies to everything NOMAD provides: [FAQ](FAQ.md), [CONTRIBUTING](CONTRIBUTING.md), and the docs in `admin/docs/`.

## Two ways to run it

| Situation | Do this |
| --- | --- |
| A Debian or Ubuntu machine you keep running (server mode) | `sudo bash install/install_redline.sh --storage /path/to/vault` |
| Any Linux or macOS machine, nothing installed (portable mode) | `sh start.sh` from the drive (see [docs/redline-portable.md](docs/redline-portable.md)) |

Both modes use the same folder. In server mode, the vault is NOMAD's storage: `zim/` is the Kiwix library and `maps/` holds the map files. Nothing is copied, and the same drive still boots portable mode.

After the server install, open `http://<host>:8080` and install **Redline Field Assistant** from the dashboard. It opens at `http://<host>:8088`. If no AI backend is configured yet, NOMAD's AI Assistant switches to Redline's router.

## Which component won

Each component was compared one by one. The better one is kept, and Redline's version stays available where it still does something NOMAD's cannot.

| Component | Used | Why |
| --- | --- | --- |
| Dashboard, app install, updates | NOMAD | Redline had none |
| Information library (Kiwix) | NOMAD | Catalog browser, Wikipedia selector, and auto-update. It now serves Redline's 334 ZIMs directly |
| Education, notes, data tools, Supply Depot, drug reference, benchmark | NOMAD | Redline had none |
| Mesh radio (Meshtastic, MeshCore) | NOMAD | Web clients and a daemon. Redline keeps its Reticulum archive and manuals in the library |
| AI runtime | **Redline** | llama.cpp with CUDA across several cards, Vulkan for AMD and Intel (no ROCm needed), Metal, and CPU fallback. Each question goes to the best model that fits and stays fast, and model choices are backed by `eval/`. It serves NOMAD's chat and the Knowledge Base's embeddings through `/v1`. Ollama remains an option |
| Chat and uploaded documents | NOMAD | Chat history, uploads, and Qdrant semantic search, now backed by the Redline router |
| Answers from the survival library | **Redline** | A page-level index of the PDF library. Answers cite the exact page and say when the library has no answer |
| Map viewer and region downloads | NOMAD | Redline's US street map shows up in it automatically. The map opens on Boise |
| Map field tools | **Redline** | Address search, bearings, position fixes from compass bearings, sun bearing, and nearest water, fuel, medical, and parts. These are under Redline's Map tab |
| Content downloads | Both | NOMAD's for ZIMs and maps, `redline fetch` for the PDF library, models, OS images, drivers, and source code, within a size budget |
| Offline boot and portable mode | **Redline** | NOMAD needs Docker on Debian. Redline starts from a drive on any Linux or macOS machine |
| Playbooks | **Redline** | Shown in NOMAD's Docs as *field-* pages and embedded in the Knowledge Base, so the AI Assistant can cite them |

## Playbooks

| Playbook | Topic |
| --- | --- |
| 01, 02 | Boise first 72 hours after a nuclear attack, and the local threat map: targets, upwind sites, Boise River dams, canals, exits, phone numbers |
| 03, 08 | Shelter, water, and power |
| 04, 10, 13 | Vegan food system, ferments and kitchen, nutrition and supplement stockpile (B12, iodine, vitamin D, omega-3) |
| 05 | Preserving, fermenting, brewing |
| 06 | 2022 GMC Yukon XL Denali |
| 12 | 2027 Toyota GR86 Premium |
| 07, 11 | Rebuilding compute, and running on any hardware |
| 09 | Trauma first aid |

## Updating

```sh
bash install/update_redline.sh          # merge upstream NOMAD, rebuild both images, recreate containers
bash install/update_redline.sh --no-merge
```

NOMAD's in-app self-update is not installed here, because it would replace this fork's admin image with upstream's. Apps and content still update from the Command Center.

## Building and testing

```sh
go test ./...                                    # Redline router, fetch, index
(cd admin && npm ci && npx tsc --noEmit && npm run test:unit)
docker build -f redline.Dockerfile -t redline/nomad-redline:local .
docker build -t redline/nomad-admin:local .
```

Model accuracy and router speed claims are measured. See `eval/` and [docs/gpu-tests.md](docs/gpu-tests.md).

## Changes from upstream Project NOMAD

As Apache-2.0 section 4(b) requires, these upstream files were modified:

- `Dockerfile`: copies `playbooks/` into Docs as `field-*.md`.
- `admin/app/services/docker_service.ts`: GPU passthrough for `nomad_redline` (CUDA, or `/dev/dri` for Vulkan with a CPU fallback), and adopts Redline as the AI backend when none is set.
- `admin/app/services/docs_service.ts`: orders field playbooks and titles them from their first heading.
- `admin/database/seeders/service_seeder.ts`, `admin/constants/service_names.ts`, `admin/inertia/lib/icons.ts`: the Redline Field Assistant service.
- `admin/inertia/components/maps/MapComponent.tsx`: the default map view is Boise.
- `admin/tests/unit/docs_markdoc.spec.ts`: validates every playbook.
- `README.md`, `.gitignore`, `.dockerignore`.

Added: `cmd/`, `internal/`, `catalog/`, `playbooks/`, `eval/`, `scripts/`, `redline.Dockerfile`, `install/install_redline.sh`, `install/update_redline.sh`, `install/redline-entrypoint.sh`, `docs/`, `start.sh`, `start.command`.

## License

Apache License 2.0, as upstream. See [LICENSE](LICENSE). Project NOMAD is by Crosstalk Solutions, LLC. This fork is not affiliated with or endorsed by them.
