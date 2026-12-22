#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

case "$#:${1:-}" in
  0:) CONTROLLER_QUIET_TREE_MODE='' ;;
  1:--before) CONTROLLER_QUIET_TREE_MODE=before ;;
  1:--missing-state) CONTROLLER_QUIET_TREE_MODE='missing-state' ;;
  *) echo 'usage: bash scripts/e2e/controller-quiet-tree.sh [--before|--missing-state]' >&2; exit 2 ;;
esac
export CONTROLLER_QUIET_TREE_MODE LEGION_E2E_REPO_ROOT="$root"
say() { printf '%s\n' "$*"; }
controller_rig_omp_binary
controller_rig_unset_session
controller_rig_prebuilt "${LIVE_RIG_PREBUILT:-}" "$root"
LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout \
  live_rig_proof 'controller quiet tree' controller-quiet-tree '^TestControllerInboundLive$/^quiet-tree$' \
    "${CONTROLLER_QUIET_TREE_EVIDENCE_DIR:-}" pass standin
