#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
[ "$#" -eq 0 ] || refuse "unknown arguments '$*': this script takes no argument"
evidence_root=${PROVEN_SESSIONS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-proven-sessions-evidence.XXXXXXXX")}

control_failed_at_the_forged_writes() {
  local status=$1 log=$evidence_root/control/proof.log
  [ "$status" -eq 1 ] || fail "the control's run ended with status $status, want 1; see $log"
  grep -Fxq 'PROVEN_SESSIONS_CONTROL_MATCHED' "$log" ||
    fail "the driver did not confirm the two expected failures and no others; see $log"
}

proven_sessions_started=$SECONDS
mkdir -p "$evidence_root"
transcript_to "$evidence_root/transcript.log"
finish() {
  local status=$?
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$status" \
    "proven sessions e2e: PASS in $((SECONDS - proven_sessions_started))s (evidence: $evidence_root)" \
    "proven sessions e2e: FAIL at $check after $((SECONDS - proven_sessions_started))s (evidence: $evidence_root)"
}
trap finish EXIT

begin prerequisites
require_test_pg_dsn go awk python3
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-proven-sessions-driver.XXXXXXXX")
require_nats_server
export LEGION_E2E_NATS_BIN=$nats_bin
pass

begin driver
proven_sessions_driver=$work/proven-sessions.test
build_daemon_driver "$proven_sessions_driver" || fail "the driver did not build"
note "built $proven_sessions_driver with -tags e2e; the control and the proof both run it"
pass

begin control
export LEGION_E2E_PROVEN_SESSIONS=off
rm -f "$evidence_root/control/proof.log"
set +e
(
  set -e
  live_daemon_proof 'proven sessions control' proven-sessions-control TestProvenSessionsLive \
    "$evidence_root/control" '' "$proven_sessions_driver"
)
status=$?
set -e
control_failed_at_the_forged_writes "$status"
note "with proven sessions off, Dispatch took the forged role holders and the forged architect's todo, and every other check held"
pass

begin proof
export LEGION_E2E_PROVEN_SESSIONS=on
(
  live_daemon_proof 'proven sessions proof' proven-sessions TestProvenSessionsLive \
    "$evidence_root/run" '' "$proven_sessions_driver"
)
pass
run_end
