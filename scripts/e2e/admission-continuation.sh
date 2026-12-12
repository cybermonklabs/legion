#!/usr/bin/env bash
# Real daemon, scratch Dispatch, PostgreSQL and JetStream. The agent runtime records launches
# and speaks the worker protocol; the pod case uses the real Sandbox runtime and pod builder.
# A prebuilt Dispatch is required so the timed proof never builds another program inside Go.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
: "${LEGION_E2E_ADMISSION_DISPATCH_BIN:?name a prebuilt packages/envoy/cmd/dispatch executable}"
[ -x "$LEGION_E2E_ADMISSION_DISPATCH_BIN" ] || {
  echo "FAIL prerequisites: LEGION_E2E_ADMISSION_DISPATCH_BIN is not executable" >&2
  exit 2
}
if [ -n "${ADMISSION_CONTINUATION_DRIVER:-}" ] && [ ! -x "$ADMISSION_CONTINUATION_DRIVER" ]; then
  echo "FAIL prerequisites: ADMISSION_CONTINUATION_DRIVER is not executable" >&2
  exit 2
fi
proof_evidence=${ADMISSION_CONTINUATION_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-admission-continuation-evidence.XXXXXXXX")}
mkdir -p "$proof_evidence"
proof_evidence=$(cd "$proof_evidence" && pwd)
export LEGION_E2E_ADMISSION_DISPATCH_BIN
export LEGION_E2E_ADMISSION_EVIDENCE_DIR="$proof_evidence"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# This is one literal top-level name. live_daemon_proof checks its --- PASS line and refuses a
# skip or an empty selection. The sixth argument avoids even the driver's build in a timed run.
live_daemon_proof 'admission continuation' admission-continuation TestAdmissionContinuationLive \
  "$proof_evidence" "${ADMISSION_CONTINUATION_TIMEOUT:-20m}" "${ADMISSION_CONTINUATION_DRIVER:-}"
