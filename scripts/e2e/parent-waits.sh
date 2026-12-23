#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

parent_waits_evidence=${PARENT_WAITS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parent-waits-evidence.XXXXXXXX")}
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
# A Bazel target hands the driver (LEGION_E2E_DRIVER, lib/live-daemon-proof.sh's header), and with
# it the nats-server and loopbackhost, so the run builds no Go program and needs no go.
if [ -n "${LEGION_E2E_DRIVER:-}" ]; then
  require_test_pg_dsn awk python3
else
  require_test_pg_dsn go awk python3
fi
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parent-waits-driver.XXXXXXXX")
require_nats_server
export LEGION_E2E_NATS_BIN=$nats_bin
pass

begin driver
if [ -n "${LEGION_E2E_DRIVER:-}" ]; then
  parent_waits_driver=$(runfile "$LEGION_E2E_DRIVER")
  note "the caller built $parent_waits_driver with -tags e2e and handed it over; every fresh-broker run uses it"
else
  parent_waits_driver=$work/parent-waits.test
  build_daemon_driver "$parent_waits_driver" || fail "the driver did not build"
  note "built $parent_waits_driver with -tags e2e; every fresh-broker run uses it"
fi
pass

begin released-child
(
  live_daemon_proof 'parent waits released child' parent-waits TestParentWaitsLive \
    "$parent_waits_evidence/released-child" '' "$parent_waits_driver"
)
pass

begin close-before-echo
(
  live_daemon_proof 'parent waits close before echo' parent-waits-close TestParentWaitsCloseEchoLive \
    "$parent_waits_evidence/close-before-echo" '' "$parent_waits_driver"
)
pass

begin testing-echo-before-close
(
  live_daemon_proof 'parent waits testing echo before close' parent-waits-testing-echo \
    TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive \
    "$parent_waits_evidence/testing-echo-before-close" '' "$parent_waits_driver"
)
pass

begin late-testing-echo
(
  live_daemon_proof 'parent waits late testing echo' parent-waits-late-echo \
    TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive \
    "$parent_waits_evidence/late-testing-echo" '' "$parent_waits_driver"
)
pass

begin reopen-before-close-echo
(
  live_daemon_proof 'parent waits reopen before close echo' parent-waits-reopen \
    TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive \
    "$parent_waits_evidence/reopen-before-close-echo" '' "$parent_waits_driver"
)
pass

begin closed-root-child
(
  live_daemon_proof 'parent waits closed root child' parent-waits-root-child \
    TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive \
    "$parent_waits_evidence/closed-root-child" '' "$parent_waits_driver"
)
pass

begin restart-late-testing-echo
(
  live_daemon_proof 'parent waits restart late testing echo' parent-waits-restart-echo \
    TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive \
    "$parent_waits_evidence/restart-late-testing-echo" '' "$parent_waits_driver"
)
pass

begin restart-caught-up-listing
(
  live_daemon_proof 'parent waits restart caught up listing' parent-waits-restart-listing \
    TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive \
    "$parent_waits_evidence/restart-caught-up-listing" '' "$parent_waits_driver"
)
pass

begin restart-person-move
(
  live_daemon_proof 'parent waits restart person move' parent-waits-restart-person \
    TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive \
    "$parent_waits_evidence/restart-person-move" '' "$parent_waits_driver"
)
pass

begin restart-person-roundtrip
(
  live_daemon_proof 'parent waits restart person round trip' parent-waits-restart-person-roundtrip \
    TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive \
    "$parent_waits_evidence/restart-person-roundtrip" '' "$parent_waits_driver"
)
pass

begin equal-sequence-todo
(
  live_daemon_proof 'parent waits equal sequence todo' parent-waits-equal-todo \
    TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive \
    "$parent_waits_evidence/equal-sequence-todo" 5m "$parent_waits_driver"
)
pass

begin held-boot-listing
(
  live_daemon_proof 'parent waits held boot listing' parent-waits-held-boot \
    TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheParentLive \
    "$parent_waits_evidence/held-boot-listing" '' "$parent_waits_driver"
)
pass

begin held-retry-listing
(
  live_daemon_proof 'parent waits held retry listing' parent-waits-held-retry \
    TestARetryListingPreparedBeforeTheChecksCloseKeepsTheParentLive \
    "$parent_waits_evidence/held-retry-listing" '' "$parent_waits_driver"
)
pass

begin held-listing-person
(
  live_daemon_proof 'parent waits held listing person move' parent-waits-held-person \
    TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive \
    "$parent_waits_evidence/held-listing-person" '' "$parent_waits_driver"
)
pass

begin retry-after-close-person
(
  live_daemon_proof 'parent waits retry after close person move' parent-waits-retry-close-person \
    TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive \
    "$parent_waits_evidence/retry-after-close-person" '' "$parent_waits_driver"
)
pass

begin retry-after-close-echo
(
  live_daemon_proof 'parent waits retry after close echo' parent-waits-retry-close-echo \
    TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive \
    "$parent_waits_evidence/retry-after-close-echo" '' "$parent_waits_driver"
)
pass

begin stale-marked-todo
(
  live_daemon_proof 'parent waits stale marked todo' parent-waits-marked-todo \
    TestARealMirrorReadingOfAnEndedChangesMarkedTodoKeepsTheParentLive \
    "$parent_waits_evidence/stale-marked-todo" '' "$parent_waits_driver"
)
pass

begin unmarked-mirror-todo
(
  live_daemon_proof 'parent waits unmarked mirror todo' parent-waits-unmarked-todo \
    TestANewerUnmarkedTodoReadingHoldsTheParentBeforeItsEventLive \
    "$parent_waits_evidence/unmarked-mirror-todo" '' "$parent_waits_driver"
)
pass

begin unmarked-after-marked
(
  live_daemon_proof 'parent waits unmarked todo after marked write' parent-waits-unmarked-after-marked \
    TestAFreshUnmarkedTodoHoldsTheParentWithAnEarlierWriteIdentityLive \
    "$parent_waits_evidence/unmarked-after-marked" '' "$parent_waits_driver"
)
pass
run_end
