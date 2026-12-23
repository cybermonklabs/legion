#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 || ! $1 =~ ^[a-z0-9]+(-[a-z0-9]+)*$ ]]; then
  printf 'Usage: %s CASE\n' "${0##*/}" >&2
  exit 2
fi

# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

live_rig_dispatch_case=$1
live_rig_proof "engine contract" engine-contract "^TestEngineContract$/^$1\$" "${ENGINE_CONTRACT_EVIDENCE_DIR:-}"
