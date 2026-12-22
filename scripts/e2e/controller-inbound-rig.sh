#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo 'usage: bash scripts/e2e/controller-inbound-rig.sh' >&2
  exit 2
fi
say() { printf '%s\n' "$*"; }
controller_rig_omp_binary
controller_rig_unset_session
controller_rig_prebuilt "${LIVE_RIG_PREBUILT:-}" "$root"
export LEGION_E2E_REPO_ROOT="$root"
LIVE_RIG_LISTENER=checkout LIVE_RIG_DISPATCH=checkout \
  live_rig_proof 'controller inbound rig' controller-inbound-rig '^TestControllerInboundLive$' \
    "${CONTROLLER_INBOUND_EVIDENCE_DIR:-}" pass standin
