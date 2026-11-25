#!/bin/bash
#
# Redline: Project NOMAD with the Redline field assistant, installed from this checkout.
#
#   sudo bash install/install_redline.sh                         # storage at /opt/project-nomad/storage
#   sudo bash install/install_redline.sh --storage /path/vault   # an existing Redline vault becomes NOMAD storage
#
# Differences from install_nomad.sh, whose checks and helpers this script reuses:
#   - Both images are built here from this checkout (redline/nomad-admin:local and
#     redline/nomad-redline:local). Nothing is pulled from the upstream admin registry,
#     so the fork's admin changes cannot be overwritten by an upstream image.
#   - The updater sidecar is left out: it would replace the fork with upstream images.
#     Update with install/update_redline.sh, which merges upstream and rebuilds.
#   - Storage can be an existing Redline vault. Its zim/ and maps/ are what Kiwix and
#     the map use, so nothing is copied, and the same folder still boots from a drive.

REDLINE_REPO=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=install_nomad.sh
source "${REDLINE_REPO}/install/install_nomad.sh"

WHIPTAIL_TITLE="Redline (Project NOMAD fork) Installation"
REDLINE_STORAGE="${NOMAD_DIR}/storage"
ADMIN_IMAGE="redline/nomad-admin:local"
REDLINE_IMAGE="redline/nomad-redline:local"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --storage) REDLINE_STORAGE=$(realpath -m "$2"); shift 2 ;;
    *) echo "Unknown option: $1"; exit 1 ;;
  esac
done

render_redline_compose() {
  local out="$1"
  cp "${REDLINE_REPO}/install/management_compose.yaml" "$out"
  # Local images only.
  sed -i "s|image: ghcr.io/crosstalk-solutions/project-nomad:latest|image: ${ADMIN_IMAGE}|" "$out"
  sed -i "/image: ${ADMIN_IMAGE//\//\\/}/{n;s|pull_policy: always|pull_policy: never|}" "$out"
  # Drop the updater sidecar (everything from "  updater:" up to the next service).
  sed -i '/^  updater:/,/^  disk-collector:/{/^  disk-collector:/!d}' "$out"
  # Storage location, in all three places the compose file names it.
  sed -i "s|/opt/project-nomad/storage|${REDLINE_STORAGE}|g" "$out"
}

build_redline_images() {
  echo -e "${YELLOW}#${RESET} Building ${ADMIN_IMAGE} from ${REDLINE_REPO} (several minutes)...\\n"
  sudo docker build -t "$ADMIN_IMAGE" -f "${REDLINE_REPO}/Dockerfile" \
    --build-arg VERSION="$(git -C "$REDLINE_REPO" describe --tags --always 2>/dev/null || echo redline)" \
    "$REDLINE_REPO" || { echo -e "${RED}#${RESET} Admin image build failed."; exit 1; }
  echo -e "${YELLOW}#${RESET} Building ${REDLINE_IMAGE}...\\n"
  sudo docker build -t "$REDLINE_IMAGE" -f "${REDLINE_REPO}/redline.Dockerfile" "$REDLINE_REPO" \
    || { echo -e "${RED}#${RESET} Redline image build failed."; exit 1; }
  echo -e "${GREEN}#${RESET} Images built.\\n"
}

prepare_redline_storage() {
  sudo mkdir -p "${REDLINE_STORAGE}/logs" "${REDLINE_STORAGE}/zim" "${REDLINE_STORAGE}/maps/pmtiles" "${REDLINE_STORAGE}/redline-cache"
  sudo touch "${REDLINE_STORAGE}/logs/admin.log"
  # Redline's CONUS street map is the same Protomaps basemap NOMAD's map reads. A hard
  # link shows it in NOMAD's map at no cost in space (same filesystem only).
  local streets="${REDLINE_STORAGE}/maps/streets.pmtiles"
  local linked="${REDLINE_STORAGE}/maps/pmtiles/redline-conus-streets.pmtiles"
  if [[ -f "$streets" && ! -e "$linked" ]]; then
    sudo ln "$streets" "$linked" 2>/dev/null && echo -e "${GREEN}#${RESET} Redline street map linked into NOMAD's map.\\n"
  fi
  # The GPU marker is read from inside storage, wherever storage lives.
  if [[ "$REDLINE_STORAGE" != "${NOMAD_DIR}/storage" && -f "${NOMAD_DIR}/storage/.nomad-gpu-type" ]]; then
    sudo cp "${NOMAD_DIR}/storage/.nomad-gpu-type" "${REDLINE_STORAGE}/" 2>/dev/null || true
  fi
}

install_redline_helper_scripts() {
  sudo cp "${REDLINE_REPO}/install/start_nomad.sh" "${REDLINE_REPO}/install/stop_nomad.sh" "${NOMAD_DIR}/"
  sudo tee "${NOMAD_DIR}/update_redline.sh" > /dev/null <<EOF
#!/bin/bash
exec bash "${REDLINE_REPO}/install/update_redline.sh" "\$@"
EOF
  sudo chmod +x "${NOMAD_DIR}/start_nomad.sh" "${NOMAD_DIR}/stop_nomad.sh" "${NOMAD_DIR}/update_redline.sh"
}

configure_redline_compose() {
  local compose_file_path="${NOMAD_DIR}/compose.yml"
  download_management_compose_file "$preflight_compose_file"
  # download_management_compose_file seeds credentials; nothing else to change.
  echo -e "${GREEN}#${RESET} Compose file uses storage ${REDLINE_STORAGE}.\\n"
  [[ -f "$compose_file_path" ]] || exit 1
}

redline_success_message() {
  echo -e "${GREEN}#${RESET} Redline (Project NOMAD fork) is installed.\\n"
  echo -e "${GREEN}#${RESET} Command Center: http://localhost:8080 or http://${local_ip_address}:8080\\n"
  echo -e "${GREEN}#${RESET} Install 'Redline Field Assistant' from the dashboard. It becomes the AI Assistant's"
  echo -e "${GREEN}#${RESET} backend unless you already set one, and opens at http://${local_ip_address}:8088\\n"
  echo -e "${GREEN}#${RESET} Storage (also a Redline vault): ${REDLINE_STORAGE}\\n"
}

redline_main() {
  check_is_debian_based
  check_is_x86_64
  check_is_bash
  check_has_sudo
  ensure_dependencies_installed
  check_is_debug_mode

  banner
  get_install_confirmation
  accept_terms
  ensure_docker_installed
  check_docker_compose
  setup_nvidia_container_toolkit
  get_local_ip

  preflight_compose_file=$(mktemp)
  trap cleanup_preflight_compose_file EXIT
  render_redline_compose "$preflight_compose_file"
  run_host_preflight "$preflight_compose_file"

  create_nomad_directory
  prepare_redline_storage
  build_redline_images
  install_redline_helper_scripts
  configure_redline_compose
  start_management_containers
  verify_gpu_setup
  prepare_redline_storage
  redline_success_message
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  redline_main
fi
