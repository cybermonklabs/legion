#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

parent_waits_evidence=${PARENT_WAITS_EVIDENCE_DIR:-$(mktemp -d "${TEST_UNDECLARED_OUTPUTS_DIR:-${TMPDIR:-/tmp}}/legion-e2e-parent-waits-evidence.XXXXXXXX")}
parent_waits_started=$SECONDS
mkdir -p "$parent_waits_evidence"
transcript_to "$parent_waits_evidence/transcript.log"

finish() {
  local status=$?
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$status" \
    "parent waits e2e: PASS in $((SECONDS - parent_waits_started))s (evidence: $parent_waits_evidence)" \
    "parent waits e2e: FAIL at $check after $((SECONDS - parent_waits_started))s (evidence: $parent_waits_evidence)"
}
trap finish EXIT

begin prerequisites
if [ -n "${LEGION_E2E_DRIVER:-}" ]; then
  require_test_pg_dsn awk python3
else
  require_test_pg_dsn go awk python3
fi
pass

begin driver
if [ -n "${LEGION_E2E_DRIVER:-}" ]; then
  parent_waits_driver=$(runfile "$LEGION_E2E_DRIVER")
else
  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parent-waits-driver.XXXXXXXX")
  parent_waits_driver=$work/parent-waits.test
  build_daemon_driver "$parent_waits_driver" || fail "the driver did not build"
fi
pass

cases=(
  TestParentWaitsLive
  TestParentWaitsCloseEchoLive
  TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive
  TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive
  TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive
  TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive
  TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive
  TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive
  TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive
  TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive
  TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive
  TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive
  TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive
  TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive
  TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive
  TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive
  TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive
  TestANewerUnmarkedTodoReadingHoldsTheParentBeforeItsEventLive
  TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive
)
selection=$(IFS='|'; printf '%s' "${cases[*]}")
begin proof
PARENT_WAITS_EVIDENCE_DIR="$parent_waits_evidence" \
  LEGION_E2E_CHECKOUT_ROOT="${LEGION_E2E_CHECKOUT_ROOT:-$root}" \
  "$parent_waits_driver" -test.count=1 -test.timeout=5m -test.v -test.run "^($selection)\$" \
  2>&1 | tee "$parent_waits_evidence/proof.log" || fail "the driver failed; see $parent_waits_evidence/proof.log"
missing=$(go_tests_passed "$parent_waits_evidence/proof.log" "${cases[@]}") ||
  fail "the driver did not pass: $missing"
pass
run_end
