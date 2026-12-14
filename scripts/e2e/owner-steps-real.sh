#!/usr/bin/env bash
# Runs a real Oh My Pi or Claude Code worker, its plugin, the daemon, Dispatch and listener.
# The model and GitHub API are scripted stand-ins. The worker completes one step, reads the next
# task, declares a CI wait and receives the CI settlement through the listener. The driver checks
# the reportless call, changed retry, held slot and unsettled CI as controls.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
export LEGION_OMP_PATH="${LEGION_OMP_PATH:-${LEGION_TEST_OMP:-}}"
test_name=TestOwnerStepsThroughRealOmpLive
if [ "${1:-}" = --claude ]; then
  test_name=TestOwnerStepsThroughRealClaudeLive
  shift
  [ -x "${LEGION_TEST_CLAUDE:-}" ] || { echo 'FAIL setup: LEGION_TEST_CLAUDE must name Claude Code' >&2; exit 2; }
fi
[ "$#" -eq 0 ] || { echo 'usage: owner-steps-real.sh [--claude]' >&2; exit 2; }
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
live_rig_proof 'owner steps real host' owner-steps-real "$test_name" "${OWNER_STEPS_REAL_EVIDENCE_DIR:-}" pass standin
