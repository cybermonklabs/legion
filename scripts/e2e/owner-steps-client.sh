#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${TEST_SRCDIR:-}" ]; then
  cd "$root"
  exec bazel test //scripts:owner_steps_client_test
fi
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
previous=$(mktemp -d "${TEST_TMPDIR:?}/previous.XXXXXXXX")
archive=$(runfile "${LEGION_E2E_PREVIOUS_CLIENT:?}")
tar -xf "$archive/source.tar" -C "$previous"
tar -xf "$archive/node_modules.tar" -C "$previous"
export LEGION_E2E_PREVIOUS_CLIENT=$previous
live_daemon_proof 'owner steps client' owner-steps-client TestOwnerStepsClientLive "${OWNER_STEPS_CLIENT_EVIDENCE_DIR:-}"
