#!/usr/bin/env bash
source "$(dirname "$0")/common.sh"
[[ -d "$STATE_DIR" ]] || { log 'No lab state; nothing to remove'; exit 0; }
# A failure before runtime.env is written must not cause deletion of external resources.
if [[ ! -f "$STATE_DIR/runtime.env" ]]; then die 'Incomplete local state; inspect .state before removing it'; fi
load_state
rc=0
if k3d cluster list "$PROJECT" -o json 2>/dev/null | python3 -c 'import json,sys; sys.exit(0 if json.load(sys.stdin) else 1)'; then
  k3d cluster delete "$PROJECT" || rc=1
else
  # Handles absent or partially created cluster; do not hide Docker errors.
  if docker ps -a --filter "label=k3d.cluster=$PROJECT" --format '{{.ID}}' | grep -q .; then
    k3d cluster delete "$PROJECT" || rc=1
  fi
fi
dc down --volumes --remove-orphans || rc=1
if docker network inspect "$NETWORK" >/dev/null 2>&1; then
  owner=$(docker network inspect -f '{{index .Labels "org.rfc2136.lab"}}' "$NETWORK")
  if [[ "$owner" == "$PROJECT" ]]; then docker network rm "$NETWORK" >/dev/null || rc=1; else log 'Refusing to delete unowned Docker network'; rc=1; fi
fi
if (( rc != 0 )); then die 'Teardown incomplete; retained .state for retry'; fi
rm -rf "$STATE_DIR"
log 'Lab removed; shared image/chart cache retained'
