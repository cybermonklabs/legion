#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${TEST_SRCDIR:-}" ]; then
  cd "$root"
  exec bazel test //scripts:owner_steps_client_test
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
LEGION_E2E_PREVIOUS_CLIENT=$(runfile "${LEGION_E2E_PREVIOUS_CLIENT:?}")
export LEGION_E2E_PREVIOUS_CLIENT
live_daemon_proof 'owner steps client' owner-steps-client TestOwnerStepsClientLive "${OWNER_STEPS_CLIENT_EVIDENCE_DIR:-}"
