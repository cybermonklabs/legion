#!/usr/bin/env bash
# The live proof that a Legion phase's handoff is a record on its Dispatch issue, which the daemon
# writes from the report a worker's one completion carries (sjawhar/legion#2354's A3, A6, A7 and
# A10). The driver (packages/daemon/internal/daemon/handoff_records_live_test.go, which this
# script builds with `-tags e2e`) builds and starts the real Dispatch server from this checkout's
# packages/envoy on a database of its own, boots the whole daemon with dispatch_url at it, and
# drives the daemon's POST /legion/v1/handoff/complete and the real `dispatch` CLI
# (packages/envoy-client/bin/dispatch.ts under bun, as each claim's registered session). Each
# check prints `== <name>`, what it observed and `ok <name>`; the first that fails ends the run
# non-zero, naming it:
#   - A6: a 40 KB body written with `dispatch handoff-write` reads back byte for byte with
#     `dispatch handoff-read`, and two writes are versions 1 and 2; control: a body of the cap plus
#     one byte (262145) is refused 413 CAP_EXCEEDED by Dispatch, which owns every bound, both
#     through the CLI and sent raw;
#   - A3: the planner's completion with no report is refused 400 HANDOFF_REPORT_REQUIRED, the
#     issue stays in planning and Dispatch holds no record of it; control: the same completion
#     with its report moves the issue to implementing, and Dispatch holds the report byte for byte
#     as version 1 of the plan record, written for the planner's session;
#   - A7: the tester's passing completion with its report is written as version 1 of the test
#     record under the tester's session, and the reviewer the daemon starts takes a task the
#     daemon publishes to its role over Envoy, naming that version, the tester's session and the
#     report, and reads the record back;
#   - rounds: the implementer's round-1 and round-2 completions are versions 1 and 2 of the
#     implement record, around the tester's failing report, and each tester task the daemon
#     publishes names the version and carries the report of the round it tests;
#   - completion head: the real findHandoffReport (packages/pi-shared/src/handoff-record.ts), run
#     under bun through scripts/e2e/completion-head.ts, builds for the tester, the planner and the
#     reviewer a completion whose commit is the head the report names, beside the report; control:
#     reports naming no head give completions with no commit at all, and a claim of another issue
#     gets none;
#   - A10: with the Dispatch process stopped the planner's completion with its report is refused
#     502 DISPATCH_WRITE_FAILED, the phase unchanged; control: Dispatch restarted on the same
#     database, the same completion is accepted and GET /api/v1/issues/<KEY>/handoffs (what
#     Conversation lists) holds its one record;
#   - retry: that completion sent again is answered 409 HANDOFF_ALREADY_RECORDED, and sent again
#     with another report is refused 409 HANDOFF_RETRY_CHANGED; Dispatch still holds one record.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/handoff-records.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension, which Dispatch's migrations
# create) and drops it on exit. That server must be this machine's: prerequisites reads the DSN
# with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. This script starts no
# database. The broker is the run's own: a
# nats-server from LEGION_E2E_NATS_BIN, or the one built at packages/envoy's pin.
# HANDOFF_RECORDS_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is unset,
# kept and printed) keeps the transcript, the nats-server's log, the daemon's, Dispatch's
# (dispatch.log) and the driver's output. Nothing reaches github.com or a deployed Dispatch: the run
# is self-contained, so the integration issue after it runs it again on main as it is. A run takes
# two to four minutes, most of it building Dispatch and the driver. The run around the driver is
# lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'handoff records' handoff-records TestHandoffRecordsLive \
  "${HANDOFF_RECORDS_EVIDENCE_DIR:-}"
