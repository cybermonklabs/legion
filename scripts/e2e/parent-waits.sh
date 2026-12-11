#!/usr/bin/env bash
# The live proof that a parent starts no phase while a Dispatch child of it is open
# (dispatch://INFRA-3320's check k14, R9 to R12): a root implementing in its slot, whose architect
# releases a child under it with release_children, stands in awaiting_children at the next
# admission pass, in admission.blocked naming the child and not in admission.active; its
# implementer, in the middle of the phase, gets one message on its own Envoy role topic naming the
# child and saying the phase ended, and its architect one awaiting-children notice; the
# implementer's completion of the ended phase is refused HANDOFF_NOT_CURRENT_PHASE and the root
# stays where it is; and once the child's pull request has merged and the child is done, the root
# stands in implementing again, and its implementer gets a start whose task names the child that
# merged and asks for no merge of the default branch.
# A second run seeds the child at merging, then drives GitHub's merge to verifying and the
# daemon's checks close while the mirror still shows testing. Repeated real
# admission passes must keep the parent's phase, phase entry, slot and confirmed worker task,
# with no retirement or children-wait effect in the durable history before and after the echo.
# A newer reopen already in the mirror must hold the parent before and after it reaches the
# child record, and a filed child that was never released must hold it too.
# A third run seeds the child at merging too and drives its merge to verifying. A controller
# listing puts the daemon's testing in the mirror, newer than the child's record, and the real
# checks close then commits: its own read of the child's event log finds that testing the
# daemon's phase echo, so the child keeps its close, and three real admission passes keep the
# parent's phase, slot and confirmed worker task with no parent effect in the durable history.
# A fourth run closes with the mirror at the record's own sequence, then the late testing echo
# reaches the child's record, then the close echo does, and the parent keeps its work after each
# while the record keeps the child closed. A fifth run puts a person's reopen in the mirror before
# the close echo reaches the record; once the close echo and then the reopen apply, the reopen
# holds the parent. A sixth run closes a child that ran as a tree of its own and moves it to
# in_progress with no legion label: the parent keeps its work before the move's event and after.
# A seventh run makes the fourth run's close with its done write held unmade, and restarts the
# daemon: while none runs, the testing echo reaches the stream, and the listing shows the child
# at testing while the consumer is behind the stream: the listing's own read of the child's log
# finds the daemon's testing, the boot records that reading with the close kept before admission's
# pass, and the echo, once the consumer applies it, is outdated. An eighth run makes the same
# restart with the echo in Dispatch's event log alone, so the consumer stands caught up and the
# boot's listing applies at once: its preparation reads the child's log over the HTTP route,
# finds the daemon's own testing the newest status change, and the record keeps the close. Two
# further caught-up restarts show a person's title edit and same-status write without a new move;
# both keep the close and the parent's work. In the seventh and eighth runs, the parent keeps its
# work across the restart, the done write and its echo, and a person's reopen after them holds it.
# A ninth run puts a person's move of the closed child to in_progress after the daemon's testing,
# both in that log alone: the caught-up listing applies the move, and it holds the parent. A tenth
# run first applies the testing echo through the real consumer, then restarts with a person's
# in_progress and testing round trip in the log alone; the listing applies testing despite its
# equality with the last observed Dispatch status, and holds the parent.
# An eleventh run seeds a closed own-tree child whose last observed Dispatch status is todo at
# sequence 1, with its legion label retained, then restarts through the real boot listing with
# no new stream event. The child must keep its phase, status, generation and sequence, and the
# parent must keep its work with no parent effect in the durable history. This case seeds the
# close rather than executing the close handler.
# That run gets a 5m test deadline: it restarts a seeded fixture and waits for no merge or
# held close.
# Three more runs prepare a verifying child's testing listing, the daemon's testing also in the
# mirror, before its real checks close: boot and HTTP-503 retry listings held behind another event,
# whose close consumes the daemon's echo and keeps the parent's work through release and the done
# echo, and a person's history-only round trip under that same hold, whose fresh move must apply
# and hold the parent.
# Two more runs answer the boot's history read of a verifying child with HTTP 503, so the boot
# leaves it out, and commit its real checks close before the first retry pass, with the consumer
# caught up. That pass applies a person's history-only round trip, which holds the parent, or the
# close keeps itself over the daemon's own testing and the parent's work.
# Three more runs read mirror-only todos through the actual controller's HTTP source recovery.
# A failed after-merge check starts a real next change and its marked todo request; a passing read
# ends that change and the real checks close commits while later status writes stay unrun.
# The marked todo keeps the close and parent's work before and after native delivery and across
# later admission passes with no reading. After the native identity sweep, a non-status comment
# raises the reading sequence but its consumed status source still keeps that work.
# A person's subsequent away-and-back todo, a fresh unmarked todo after a real close, and the
# architect's actual rerun_child todo before its route applies must each hold the parent.
# Three outage runs repeat the held boot listing, the held retry listing and the retry after the
# close, with the close's own read of the child's event log from sequence 0 answered HTTP 503: the
# close stands, the parent waits on the child with a Warn naming it, and only the held listing's
# release or the retry then proves the daemon's testing, keeps the close and ends the wait through
# admission with a new start of the parent's phase.
# A further run holds the close echo and a person's in_progress event back while the controller
# reads that in_progress: it holds the parent before the event applies and after.
# The last run fails the close's source read the same way, then lets the next controller reading
# prove the daemon's testing and end the wait; the parent waits through the outage.
# The whole daemon is booted by the function
# `legion start` calls, over a real PostgreSQL and a real nats-server, and driven through
# Dispatch's and GitHub's envelopes on the ENVOY_NOTIFICATIONS stream, the daemon's own HTTP
# routes and its worker stream, plus real controller ticks through the supervising hook.
# The driver speaks the stream as `legion worker-shim` does. It reads the state API, persisted
# records and durable outbox history, Dispatch's and the listener's stand-ins, and the
# implementer's connection (packages/daemon/internal/daemon/parent_waits*_live_test.go,
# built with `-tags e2e`). Each check prints `== <name>`, what it observed and
# `ok <name>`; the first that fails ends the run non-zero, naming it.
#
# Run it from a checkout on a Linux host with go, awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/parent-waits.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. The broker is the run's own: a
# nats-server from LEGION_E2E_NATS_BIN, or the pinned one this script installs with `go install`
# into a GOBIN of its own. Each test gets a fresh broker and JetStream store, stopped on any exit;
# one built driver binary runs the twenty-four tests. PARENT_WAITS_EVIDENCE_DIR (default a fresh
# directory under TMPDIR, or /tmp when unset, kept and printed) keeps the transcript, plus each
# test's broker, daemon and driver logs under released-child/, close-before-echo/,
# testing-echo-before-close/, late-testing-echo/, reopen-before-close-echo/, closed-root-child/,
# restart-late-testing-echo/, restart-caught-up-listing/, restart-person-move/,
# restart-person-roundtrip/, equal-sequence-todo/, held-boot-listing/, held-retry-listing/,
# held-listing-person/, retry-after-close-person/, retry-after-close-echo/, stale-marked-todo/,
# unmarked-mirror-todo/, rerun-before-apply/, held-boot-listing-outage-recovery/,
# held-retry-listing-outage-recovery/, retry-after-close-echo-outage-recovery/,
# person-reading-before-close-echo/ and failed-history-read-recovery/. It needs no kube context, no
# tmux, no agent and no GitHub, so it runs in a Legion pod, in CI and on a devbox alike. CI runs it
# unchanged; it runs none of the negative controls, each of which changes the daemon and is run
# by hand. docs/parent-waits.md names each control's exact change, whether it runs this whole
# script or one test alone, and the assertion it must fail at once its setup has passed.
# The record unit test TestARecordedChildMovedToBacklogOrTriageDoesNotHoldItsParentBeforeItsEvent,
# not this script, holds the rule that a newer backlog or triage parks a recorded child.
# The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

parent_waits_evidence=${PARENT_WAITS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parent-waits-evidence.XXXXXXXX")}
parent_waits_started=$SECONDS
mkdir -p "$parent_waits_evidence"
transcript_to "$parent_waits_evidence/transcript.log"

# Each lib run sets its own work directory, broker and EXIT trap in a subshell, so this shell's
# work stays the shared driver's directory. Only this shell removes it, and its end mark is
# independent of all lib runs' marks.
finish() {
  local status=$?
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$status" \
    "parent waits e2e: PASS in $((SECONDS - parent_waits_started))s (evidence: $parent_waits_evidence)" \
    "parent waits e2e: FAIL at $check after $((SECONDS - parent_waits_started))s (evidence: $parent_waits_evidence)"
}
trap finish EXIT

begin prerequisites
require_test_pg_dsn go awk python3
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parent-waits-driver.XXXXXXXX")
require_nats_server
export LEGION_E2E_NATS_BIN=$nats_bin
pass

begin driver
parent_waits_driver=$work/parent-waits.test
build_daemon_driver "$parent_waits_driver" || fail "the driver did not build"
note "built $parent_waits_driver with -tags e2e; every fresh-broker run uses it"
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

begin rerun-before-apply
(
  live_daemon_proof 'parent waits rerun before apply' parent-waits-rerun-todo \
    TestARerunChildsUnmarkedTodoReadingHoldsBeforeTheRouteAppliesLive \
    "$parent_waits_evidence/rerun-before-apply" '' "$parent_waits_driver"
)
pass

begin held-boot-listing-outage-recovery
(
  live_daemon_proof 'parent waits held boot listing outage recovery' parent-waits-held-boot-outage \
    TestAHeldBootListingReleasedAfterACloseSourceOutageEndsTheWaitLive \
    "$parent_waits_evidence/held-boot-listing-outage-recovery" '' "$parent_waits_driver"
)
pass

begin held-retry-listing-outage-recovery
(
  live_daemon_proof 'parent waits held retry listing outage recovery' parent-waits-held-retry-outage \
    TestAHeldRetryListingReleasedAfterACloseSourceOutageEndsTheWaitLive \
    "$parent_waits_evidence/held-retry-listing-outage-recovery" '' "$parent_waits_driver"
)
pass

begin retry-after-close-echo-outage-recovery
(
  live_daemon_proof 'parent waits retry after close echo outage recovery' parent-waits-retry-close-echo-outage \
    TestARetryAfterACloseSourceOutageKeepsTheCloseAndEndsTheWaitLive \
    "$parent_waits_evidence/retry-after-close-echo-outage-recovery" '' "$parent_waits_driver"
)
pass

begin person-reading-before-close-echo
(
  live_daemon_proof 'parent waits person reading before close echo' parent-waits-person-reading \
    TestAPersonsNewerInProgressReadingHoldsBeforeItsEventAndTheCloseEchoLive \
    "$parent_waits_evidence/person-reading-before-close-echo" '' "$parent_waits_driver"
)
pass

begin failed-history-read-recovery
(
  live_daemon_proof 'parent waits failed history read recovery' parent-waits-failed-read \
    TestAFailedCloseSourceReadHoldsUntilTheNextControllerReadingProvesTheEchoLive \
    "$parent_waits_evidence/failed-history-read-recovery" '' "$parent_waits_driver"
)
pass
run_end
