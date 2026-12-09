#!/usr/bin/env bash
# Real Dispatch rank and Force authorization, daemon task delivery and recorded GitHub queue
# inputs. See docs/admission-signals.md for the nine rows, prerequisites and negative controls.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${LEGION_E2E_ADMISSION_DISPATCH_BIN:?name a prebuilt packages/envoy/cmd/dispatch executable}"
[ -x "$LEGION_E2E_ADMISSION_DISPATCH_BIN" ] || {
  echo "FAIL prerequisites: LEGION_E2E_ADMISSION_DISPATCH_BIN is not executable" >&2
  exit 2
}
for binary in ADMISSION_SIGNALS_DRIVER LEGION_E2E_ADMISSION_CURRENT_BIN; do
  if [ -n "${!binary:-}" ] && [ ! -x "${!binary}" ]; then
    echo "FAIL prerequisites: $binary is not executable" >&2
    exit 2
  fi
done
export LEGION_E2E_ADMISSION_DISPATCH_BIN
export LEGION_E2E_REPO_ROOT="$root"
export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
export GOMAXPROCS=2 GOGC="${GOGC:-50}"
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=1"
proof_evidence=${ADMISSION_SIGNALS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-admission-signals-evidence.XXXXXXXX")}
mkdir -p "$proof_evidence"
proof_evidence=$(cd "$proof_evidence" && pwd)
export LEGION_E2E_ADMISSION_EVIDENCE_DIR="$proof_evidence"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# The broker fixture requires Bun and the checkout's dependencies, not a deployed service.
require_dispatch_cli
live_daemon_proof 'admission signals' admission-signals TestAdmissionSignalsLive \
  "$proof_evidence" "${ADMISSION_SIGNALS_TIMEOUT:-20m}" "${ADMISSION_SIGNALS_DRIVER:-}"
