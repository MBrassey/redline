#!/bin/bash
#
# Updates this fork: merges upstream Project NOMAD into the current branch, rebuilds the
# admin and Redline images, and recreates the containers that use them. Data in storage
# is bind-mounted and untouched.
#
#   bash install/update_redline.sh            # merge upstream/main, rebuild, restart
#   bash install/update_redline.sh --no-merge # rebuild and restart from the current checkout
set -euo pipefail

REPO=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
NOMAD_DIR=/opt/project-nomad
MERGE=true
[[ "${1:-}" == "--no-merge" ]] && MERGE=false

cd "$REPO"
if $MERGE; then
  git remote get-url upstream >/dev/null 2>&1 || git remote add upstream https://github.com/Crosstalk-Solutions/project-nomad.git
  git fetch upstream main
  if ! git merge --no-edit upstream/main; then
    echo "Merge conflict with upstream. Resolve it, commit, then rerun with --no-merge."
    exit 1
  fi
fi

sudo docker build -t redline/nomad-admin:local -f Dockerfile \
  --build-arg VERSION="$(git describe --tags --always 2>/dev/null || echo redline)" .
sudo docker build -t redline/nomad-redline:local -f redline.Dockerfile .

# The admin re-seeds its service catalog on start, so new Redline catalog entries land too.
sudo docker compose -p project-nomad -f "${NOMAD_DIR}/compose.yml" up -d --force-recreate admin

if sudo docker ps -a --format '{{.Names}}' | grep -qx nomad_redline; then
  echo "Recreating nomad_redline on the new image..."
  for _ in $(seq 1 60); do
    curl -fs http://localhost:8080/api/health >/dev/null 2>&1 && break
    sleep 2
  done
  curl -fs -X POST http://localhost:8080/api/system/services/force-reinstall \
    -H 'content-type: application/json' -d '{"service_name":"nomad_redline"}' \
    && echo || echo "Reinstall request failed; use Settings > Apps > Redline Field Assistant > Reinstall."
fi
echo "Update complete."
