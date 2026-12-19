#!/usr/bin/env bash
set -euo pipefail
# The run's shell is a child subreaper, so every process the run starts stays below it
# (lib/subreaper.sh).
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# The scratch Dispatch the driver starts is built from the checkout this names: the driver runs
# from the caller's directory, where testbuild finds no checkout of its own.
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

while [ $# -gt 0 ]; do
  case "$1" in
    --leave-out)
      case "${2:-}" in
        listener) export LEGION_E2E_RIG_LEAVE_OUT=listener ;;
        grants)
          # shellcheck disable=SC2034 # lib/live-rig.sh's pinned-listener reads it
          live_rig_render_grants=no
          ;;
        *)
          echo "FAIL setup: --leave-out takes listener or grants, not '${2:-}'" >&2
          exit 2
          ;;
      esac
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --leave-out listener or --leave-out grants alone" >&2
      exit 2
      ;;
  esac
done

live_rig_proof 'live rig smoke' live-rig-smoke '^TestTheRigBootsAndItsPartsWorkTogetherLive$' "${LIVE_RIG_SMOKE_EVIDENCE_DIR:-}" pass either
