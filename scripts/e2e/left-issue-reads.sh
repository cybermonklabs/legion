#!/usr/bin/env bash
# The live proof that a read of an issue's checks that nothing will use ends when the issue leaves
# the workflow, while a read that an open production check will use stays and backs off past a
# minute, and that an issue keeps one read of its checks while its reads fail, on the real-process
# development stack: the real envoy-dispatch, on a database of its own, with its events on the
# run's broker and a GitHub App of the run's own whose every call goes to the run's stand-in of
# GitHub's REST API; and the whole daemon, which consumes Dispatch's events off the broker over the
# fake runtime and launches no agent. The daemon's dispatch_url names a
# front before that Dispatch, which holds each GET of the two issues' results route unanswered, so
# each read of their checks fails at the daemon's Dispatch client's 10 s timeout, as a read of a
# route that times out fails, and which forwards every other call. The driver is
# packages/daemon/internal/daemon/left_issue_reads_live_test.go, with the front in
# dispatch_front_live_test.go beside it, which this script builds with `-tags e2e`; its header says
# each row and each assertion.
#
# Two issues are filed through Dispatch's routes as a person, each at testing with the legion
# label, and the daemon's record of each is seeded in verifying since its merge an hour ago, with
# one read of its checks queued: K1 with no production check, and K2 with an open one, the timer
# of its bound and a Verification document with one after_merge check. The rows, in order:
#   reads-time-out: within 60 s of the boot each issue's results route has been read twice, and
#     each read the front held ended 9 to 12 s after it arrived (held-to-timeout); each issue's
#     read row has failed at least once (row-retries);
#   one-read-per-issue: once K2's read has failed 6 times, the person records a result on K2 as
#     the front holds its next read, of row R at attempt a; the daemon asked for K2's read while
#     that read was held (asked-while-held, a precondition); within 15 s after it ended K2 has one
#     close_read row, R, and the daemon logged the fold (folded); K2's next read reaches the front
#     within those 15 s (event-read-now); the daemon asked for no other read of K2 (one-ask, a
#     precondition); and for 3 minutes after the fold every read of K2 is R's at an attempt above a,
#     with none in the 2 minutes after the first read after the fold (one-row-climbs);
#   backlog: the person moves both issues to backlog through Dispatch's route, and the daemon logs
#     each one's leave (left);
#   no-reader-no-row: within 15 s of K1's leave its read row is gone (row-gone), the daemon logged
#     why for K1 (dropped-line), and for the 150 s after that the front receives no read of K1's
#     results (no-read-after-leave);
#   open-check-keeps-its-read: K2's read row and its check's timer stand (row-kept, timer-kept), and
#     once the read has failed 8 times or more its next try is at least 120 s after its last read
#     ended (backoff-past-a-minute).
# Each row prints `== <row>`, what it drove and read, and `ok <row> (<n>s)` or
# `FAIL <row> at <assertion>: ...`, and every row runs whatever an earlier one did. Any FAIL ends
# the run non-zero. scripts/e2e/docs/left-issue-reads.md says the negative controls.
#
# Run it from a checkout on a Linux host with go, awk, python3, git and jj 0.38 or later (the
# daemon's boot refuses to start without them), as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/left-issue-reads.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on, and on
# which the driver makes Dispatch's database, so its role may create databases and the server
# carries pgvector; this script starts none. That server must be this machine's: prerequisites
# reads the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything. The broker is the
# run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one built into a directory of
# the run's own.
# The driver builds envoy-dispatch from this checkout, unless CHECK_STATES_DISPATCH_BIN names one
# built from it; and the script builds the driver, unless LEFT_ISSUE_READS_DRIVER names one built
# with `go -C packages/daemon test -c -tags e2e ./internal/daemon`. LEFT_ISSUE_READS_EVIDENCE_DIR
# (default a fresh directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the
# transcript, the nats-server's log, the daemon's own (daemon.log), Dispatch's (dispatch.log), each
# read the front held (front.json), each issue's outbox rows before the backlog and after each of
# the last two rows (outbox-<key>.txt), and the driver's output. Nothing reaches github.com or a
# deployed Dispatch. The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
command -v git >/dev/null || {
  echo "FAIL setup: git is not on PATH; the daemon's boot refuses to start without it" >&2
  exit 1
}
check_jj
# The checkout the driver builds envoy-dispatch from: the driver runs from the directory this
# script was run in, not the package's.
export LEGION_E2E_REPO_ROOT="$root"
live_daemon_proof 'left issue reads' left-issue-reads TestLeftIssueReadsLive \
  "${LEFT_ISSUE_READS_EVIDENCE_DIR:-}" 30m "${LEFT_ISSUE_READS_DRIVER:-}"
