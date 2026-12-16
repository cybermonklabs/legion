#!/usr/bin/env bash
# The live proof that a parent starts no phase while a Dispatch child of it is open, and that an
# open child stops no phase already under way (dispatch://INFRA-3320's check k14, R9 to R12): a
# root implementing in its slot, whose architect sets a child under it todo with set_child_todo
# (POST /legion/v1/children/todo), keeps its phase, its slot and its implementer's turn, and no
# message reaches the implementer; the implementer's completion of the phase is taken, and the root
# then stands in awaiting_children holding the start of testing, in admission.blocked naming the
# child and not in admission.active, and its architect gets one awaiting-children notice; and once
# the child's pull request has merged and the child is done, the root stands in testing again, and
# its tester gets a start whose task names the child that merged and asks for no merge of the
# default branch.
# A second run seeds the child at merging: admission passes leave the parent's implementer at
# work while that open child stands under it, and its completion of implementing has the child
# hold the parent's next start, testing, in awaiting_children. GitHub's merge then takes the
# child to verifying and the parent back to testing, and the daemon's checks close commits while
# the mirror still shows testing. Repeated real admission passes must keep the parent's phase,
# phase entry, slot and confirmed worker task, with no replacement start or children-wait effect
# in the durable history before and after the echo. A newer reopen already in the mirror must
# stop no worker and hold the parent's next start, which its tester's completion raises, before
# and after it reaches the child record, and a filed child that was never released must hold it
# too. Admission passes leave a running parent alone whatever its children, so every later run
# reads the child at the parent's next start: the parent's worker completes its phase, and the
# next start must run where the child reads closed and wait where it reads open.
# A third run seeds the child at merging too and drives its merge to verifying. The daemon's
# checks close then commits after the daemon wrote testing but before the child's record applied
# that testing echo, while the mirror already shows testing. Three real admission passes must
# keep the parent's phase, slot and confirmed worker task, and queue no parent effect in the
# durable history, and the parent's next start must run. A fourth run takes the same close
# further: the late testing echo reaches the child's record, then the close echo does, and the
# parent keeps its work and runs its next start after each while the record keeps the child
# closed. A fifth run puts a person's reopen in the mirror before the close echo reaches the
# record; once the close echo applies, and again once the reopen applies, the reopen holds the
# parent's next start. A sixth run closes a child that ran as a tree of its own and moves it to
# in_progress with no legion label: the parent keeps its work and runs its next start before the
# move's event and after.
# A seventh run makes the third run's close with its done write held unmade, and restarts the
# daemon: while none runs, the testing echo reaches the stream and Dispatch's event log, and the
# listing shows the child at testing, so the boot holds the child's summary until the consumer
# applies the echo, which keeps the close. An eighth run makes the same restart with the echo in
# Dispatch's event log alone and no envelope on the stream, so the consumer stands caught up and
# the boot's listing applies at once: its preparation reads the child's log over the HTTP route,
# finds the daemon's own testing the newest status change, and the record keeps the close. Two
# further caught-up restarts show a person's title edit and same-status write without a new move;
# both keep the close and the parent's work. In the seventh and eighth runs, the parent keeps its
# work across the restart, the done write and its echo, and a person's reopen after them holds
# its next start.
# A ninth run puts a person's move of the closed child to in_progress after the daemon's testing,
# both in that log alone: the caught-up listing applies the move, and it holds the parent's next
# start.
# A tenth run first applies the testing echo through the real consumer, then restarts with a
# person's in_progress and testing round trip in the log alone. The naturally caught-up listing
# applies testing despite its equality with the last observed Dispatch status, and holds the
# parent's next start.
# An eleventh run seeds a closed own-tree child whose last observed Dispatch status is todo at
# sequence 1, with its legion label retained, then restarts through the real boot listing with
# no new stream event. The child must keep its phase, status, generation and sequence, and the
# parent must keep its work with no parent effect in the durable history and run its next start.
# This case seeds the close rather than executing the close handler.
# That run gets a 5m test deadline: it restarts a seeded fixture and waits for no merge or
# held close.
# Three more runs prepare a verifying child's testing listing before its real checks close:
# boot and HTTP-503 retry listings held behind another event, and a person's history-only round
# trip under that same hold. The first two keep the close and parent's work through release and
# the done echo; the person's fresh move must apply and hold the parent's next start.
# Two more runs answer the boot's history read of a verifying child with HTTP 503, so the boot
# leaves it out, and commit its real checks close before the first retry pass, with the consumer
# caught up. Once the read answers again, that pass applies a person's history-only round trip,
# which holds the parent's next start, or keeps the close over the daemon's own testing and the
# parent's work.
# Three more runs read mirror-only todos through the actual controller's HTTP source recovery.
# A failed after-merge check starts a real next change and its marked todo request; a passing read
# ends that change and the real checks close commits while later status writes stay unrun.
# The marked todo keeps the close and parent's work, and holds no next start, before and after
# native delivery and across later admission passes with no reading. After the native identity
# sweep, a non-status comment raises the reading sequence but its consumed status source still
# keeps that work and holds no next start.
# A person's subsequent away-and-back todo, a fresh unmarked todo after a real close, and the
# architect's actual rerun_child todo before its route applies must each hold the parent's next
# start.
# The whole daemon is booted by the function
# `legion start` calls, over a real PostgreSQL and a real nats-server, and driven through
# Dispatch's and GitHub's envelopes on the ENVOY_NOTIFICATIONS stream, the daemon's own HTTP
# routes and its worker stream, plus real controller ticks through the supervising hook.
# The driver speaks the stream as `legion worker-shim` does. It reads the state API, persisted
# records and durable outbox history, Dispatch's and the listener's stand-ins, and the
# implementer's and the tester's connections
# (packages/daemon/internal/daemon/parent_waits*_live_test.go, built with `-tags e2e`). Each check
# prints `== <name>`, what it observed and `ok <name>`; the first that fails ends the run non-zero,
# naming it.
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
# one built driver binary runs the nineteen tests. PARENT_WAITS_EVIDENCE_DIR (default a fresh
# directory under TMPDIR, or /tmp when unset, kept and printed) keeps the transcript, plus each
# test's broker, daemon and driver logs under released-child/, close-before-echo/,
# testing-echo-before-close/, late-testing-echo/, reopen-before-close-echo/, closed-root-child/,
# restart-late-testing-echo/, restart-caught-up-listing/, restart-person-move/,
# restart-person-roundtrip/, equal-sequence-todo/, held-boot-listing/, held-retry-listing/,
# held-listing-person/, retry-after-close-person/, retry-after-close-echo/, stale-marked-todo/,
# unmarked-mirror-todo/ and rerun-before-apply/. It needs no kube context, no tmux, no agent and no
# GitHub, so it runs in a Legion pod, in CI and on a devbox alike. Ten negative controls each change
# the daemon and run the whole script; the separate retry, held-person, retry keep-rule,
# applied-reopen and todo source controls are in docs/parent-waits.md.
# With record.ChildOpen (packages/daemon/internal/record/children_first.go)
# made to answer false for every child, the released-child run must fail at the driver's third
# step, since the implementer's completion then moves the root into testing, not awaiting_children.
# With the ChildOpen branch whose condition tests `recorded.Status == DoneStatus && child.Seq > 0`
# removed, the testing-echo run fails, because the mirrored testing, newer than the record's
# retro, reads as a reopen of the
# committed close. The close-before-echo run passes under that mutation: its mirror shows testing
# at the record's own sequence, so record.closedByRecord closes the child before ChildOpen reads it.
# Replacing the todo arm's `return ClosedMemberTodo(*recorded, child.Status, child.Seq)` with
# false fails step 6 before the newer mirrored reopen reaches the child's record. Dropping
# `recorded.DispatchStatus == DoneStatus` from the phase-status return fails testing-echo, because the
# mirrored testing, newer than the record's retro, reads as a reopen before the record applies
# Dispatch's close. With workflow's echoUnderClose
# (packages/daemon/internal/workflow/engine_dispatch.go) made to answer false, the late-testing-echo
# run fails, because the applied testing echo replaces the committed done. With that ChildOpen
# branch moved above the rule for a child that is a tree of its own, the closed-root-child run fails
# before the move's event. With the line of reconcileListing
# (packages/daemon/internal/daemon/workflow.go) that copies the status change's DaemonActor onto the
# listed fact removed, the restart-caught-up-listing run fails, because the caught-up listing's
# testing replaces the committed done. With the adjacent StatusMoveSeq assignment removed, the
# restart-person-roundtrip run fails: the person's testing is mistaken for an edit because it equals
# the last observed Dispatch status, and done hides it. Removing only
# `!stored.Outdates(record.EventSeq, summary.Seq)` from applyListed's re-admission condition
# (packages/daemon/internal/admit/admit.go) must fail the equal-sequence-todo run at the child-state
# assertion starting "equal-sequence todo listing re-admitted the committed close of own-tree
# child", before that test checks the parent's work. Making listedWrite
# (packages/daemon/internal/daemon/listed_writes.go) return no source for a status-equal listing,
# and otherwise read only for a done/done record or an open marked-write identity, must fail
# held-boot-listing at its original-snapshot child assertion after the real close and release, not
# while waiting for a history read that the mutation skips. The held retry also runs alone with the
# DaemonActor-copy control, keeping its real initial HTTP 503 and retry preparation. Unconditional
# close preservation that ignores both DaemonActor and StatusMoveSeq must fail held-listing-person
# at its fresh-person-move assertion. Restoring retryListedWritesOnce's keep rule to
# `recorded.Behind(left.seq) && (!left.inWorkflow || record.InWorkflow(*recorded))`, which drops
# an owed issue once it leaves the workflow, must fail retry-after-close-person, run alone, at
# its person-move assertion after the 503, the real close and the first retry pass.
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
run_end
