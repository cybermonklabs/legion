#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ "$#" -ne 0 ]; then
  echo 'usage: project-release-preflight.sh' >&2
  exit 2
fi

# shellcheck disable=SC2034 # read by live_rig_proof
live_rig_checkout_listener=yes
export LIVE_RIG_TEST_TIMEOUT=12m
live_rig_proof 'project release Case L setup' project-release-preflight '^TestProjectReleaseCaseLSetupLive$' "${PROJECT_RELEASE_EVIDENCE_DIR:-}" pass standin
