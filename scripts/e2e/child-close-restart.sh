#!/usr/bin/env bash
# The live proof that a Dispatch child's close survives a daemon restart and the listings the boot
# and the retry after the boot read. A child C of a root R, which implements in its slot
# throughout, is seeded at merging and driven through GitHub's merge to verifying and the daemon's
# checks close, while the echo of the daemon's own testing write of C has not reached C's record.
# Four runs restart the daemon after that close, its done write held unmade: with the testing echo
# on the stream and in Dispatch's event log, so the boot holds C's summary until the consumer
# applies the echo, which keeps the close; with that echo in the event log alone, so the caught-up
# boot listing applies at once, reads C's log over the HTTP route, finds the daemon's own testing
# the newest status change and keeps the close, and two more caught-up restarts show a person's
# title edit and same-status write that keep it too; with a person's in_progress after the echo in
# the log alone, which the listing applies; and with a person's in_progress and testing round trip
# in the log alone after the echo applied, which the listing applies despite its equality with the
# last observed Dispatch status. In the first two the done write and its echo keep the close, and a
# person's reopen after both reopens C.
# Three runs prepare a verifying C's testing listing before its real checks close: boot and
# HTTP-503 retry listings held behind another issue's delivery, which keep the close through their
# release and the done echo, and a person's history-only round trip under that same hold, which
# the listing applies as that person's fresh move.
# Two runs answer the boot's history read of a verifying C with HTTP 503, so the boot leaves it
# out, and commit its real checks close before the first retry pass, with the consumer caught up.
# Once the read answers again, that pass applies a person's history-only round trip, or keeps the
# close over the daemon's own testing.
# One run seeds a closed own-tree child whose last observed Dispatch status is todo at sequence 1,
# with its legion label retained, then restarts through the real boot listing with no new stream
# event: the child keeps its phase, status, generation and sequence. This case seeds the close
# rather than executing the close handler, and gets a 5m test deadline: it restarts a seeded
# fixture and waits for no merge or held close.
# The whole daemon is booted by the function `legion start` calls, over a real PostgreSQL and a
# real nats-server, and driven through Dispatch's and GitHub's envelopes on the
# ENVOY_NOTIFICATIONS stream, Dispatch's event log over its HTTP route, the daemon's own HTTP routes
# and its worker stream, plus real controller ticks through the supervising hook. The driver speaks
# the stream as `legion worker-shim` does. It reads C's record and mirror row, the state API and the
# daemon's log (packages/daemon/internal/daemon/child_close_restart_live_test.go, built with
# `-tags e2e`). Each check prints `== <name>`, what it observed and `ok <name>`; the first that
# fails ends the run non-zero, naming it.
#
# Run it from a checkout on a Linux host with go, awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/child-close-restart.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. The broker is the run's own: a
# nats-server from LEGION_E2E_NATS_BIN, or the pinned one this script builds into a directory
# of its own. Each test gets a fresh broker and JetStream store, stopped on any exit;
# one built driver binary runs the ten tests. CHILD_CLOSE_RESTART_EVIDENCE_DIR (default a fresh
# directory under TMPDIR, or /tmp when unset, kept and printed) keeps the transcript, plus each
# test's broker, daemon and driver logs under restart-late-testing-echo/,
# restart-caught-up-listing/, restart-person-move/, restart-person-roundtrip/, held-boot-listing/,
# held-retry-listing/, held-listing-person/, retry-after-close-person/, retry-after-close-echo/ and
# equal-sequence-todo/. It needs no kube context, no tmux, no agent and no GitHub, so it runs in a
# Legion pod, in CI and on a devbox alike. Each negative control below changes the daemon and runs
# the whole script, or the one run it names; docs/child-close-restart.md lists them.
# With workflow's echoUnderClose (packages/daemon/internal/workflow/engine_dispatch.go) made to
# answer false, the restart-late-testing-echo run fails, because the applied testing echo replaces
# the committed done. With the line of reconcileListing (packages/daemon/internal/daemon/workflow.go)
# that copies the status change's DaemonActor onto the listed fact removed, the
# restart-caught-up-listing run fails, because the caught-up listing's testing replaces the
# committed done. With the adjacent StatusMoveSeq assignment removed, the restart-person-roundtrip
# run fails: the person's testing is mistaken for an edit because it equals the last observed
# Dispatch status, and done hides it. Removing only `!stored.Outdates(record.EventSeq, summary.Seq)`
# from applyListed's re-admission condition (packages/daemon/internal/admit/admit.go) must fail the
# equal-sequence-todo run at the child-state assertion starting "equal-sequence todo listing
# re-admitted the committed close of own-tree child". Making listedWrite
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
# The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

child_close_evidence=${CHILD_CLOSE_RESTART_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-child-close-restart-evidence.XXXXXXXX")}
child_close_started=$SECONDS
mkdir -p "$child_close_evidence"
transcript_to "$child_close_evidence/transcript.log"

# Each lib run sets its own work directory, broker and EXIT trap in a subshell, so this shell's
# work stays the shared driver's directory. Only this shell removes it, and its end mark is
# independent of all lib runs' marks.
finish() {
  local status=$?
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$status" \
    "child close restart e2e: PASS in $((SECONDS - child_close_started))s (evidence: $child_close_evidence)" \
    "child close restart e2e: FAIL at $check after $((SECONDS - child_close_started))s (evidence: $child_close_evidence)"
}
trap finish EXIT

begin prerequisites
require_test_pg_dsn go awk python3
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-child-close-restart-driver.XXXXXXXX")
require_nats_server
export LEGION_E2E_NATS_BIN=$nats_bin
pass

begin driver
child_close_driver=$work/child-close-restart.test
build_daemon_driver "$child_close_driver" || fail "the driver did not build"
note "built $child_close_driver with -tags e2e; every fresh-broker run uses it"
pass

begin restart-late-testing-echo
(
  live_daemon_proof 'child close restart late testing echo' child-close-restart-echo \
    TestARestartBeforeTheLateTestingEchoKeepsTheChildsCloseLive \
    "$child_close_evidence/restart-late-testing-echo" '' "$child_close_driver"
)
pass

begin restart-caught-up-listing
(
  live_daemon_proof 'child close restart caught up listing' child-close-restart-listing \
    TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheChildsCloseLive \
    "$child_close_evidence/restart-caught-up-listing" '' "$child_close_driver"
)
pass

begin restart-person-move
(
  live_daemon_proof 'child close restart person move' child-close-restart-person \
    TestACaughtUpRestartListingOfAPersonsMoveReopensTheChildLive \
    "$child_close_evidence/restart-person-move" '' "$child_close_driver"
)
pass

begin restart-person-roundtrip
(
  live_daemon_proof 'child close restart person round trip' child-close-restart-person-roundtrip \
    TestACaughtUpRestartListingOfAPersonsRoundTripReopensTheChildLive \
    "$child_close_evidence/restart-person-roundtrip" '' "$child_close_driver"
)
pass

begin held-boot-listing
(
  live_daemon_proof 'child close held boot listing' child-close-held-boot \
    TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheChildsCloseLive \
    "$child_close_evidence/held-boot-listing" '' "$child_close_driver"
)
pass

begin held-retry-listing
(
  live_daemon_proof 'child close held retry listing' child-close-held-retry \
    TestARetryListingPreparedBeforeTheChecksCloseKeepsTheChildsCloseLive \
    "$child_close_evidence/held-retry-listing" '' "$child_close_driver"
)
pass

begin held-listing-person
(
  live_daemon_proof 'child close held listing person move' child-close-held-person \
    TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive \
    "$child_close_evidence/held-listing-person" '' "$child_close_driver"
)
pass

begin retry-after-close-person
(
  live_daemon_proof 'child close retry after close person move' child-close-retry-close-person \
    TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive \
    "$child_close_evidence/retry-after-close-person" '' "$child_close_driver"
)
pass

begin retry-after-close-echo
(
  live_daemon_proof 'child close retry after close echo' child-close-retry-close-echo \
    TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive \
    "$child_close_evidence/retry-after-close-echo" '' "$child_close_driver"
)
pass

begin equal-sequence-todo
(
  live_daemon_proof 'child close equal sequence todo' child-close-equal-todo \
    TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsCloseLive \
    "$child_close_evidence/equal-sequence-todo" 5m "$child_close_driver"
)
pass
run_end
