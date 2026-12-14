#!/usr/bin/env bash
# The live proof that the daemon logs the conflict state of an issue's pull request at the two moves
# into held that no row of the issue's transition table makes, and at the start of the task that
# replaces a stopped one: each write that changes an issue's phase while a task of the issue has a
# pull request logs `workflow: the conflict state at a phase entry`, stamped with the moment of the
# commit of the move's own line. The driver
# (packages/daemon/internal/daemon/phase_entry_holds_live_test.go, which this script builds with
# `-tags e2e`) builds and starts the real Dispatch server from this checkout's packages/envoy on a
# database of its own, boots the whole daemon with dispatch_url at it over two issues of one
# project, each given the plan `implementer reviewer`, and reads back the daemon's JSON log and its
# store. GitHub is a fake API the daemon reads on its own, which lists an issue's pull request from
# its implementer's completion on. Each check prints `== <name>`, what it observed and one line
# `ok <name>` or `FAIL <name>`; the first that fails ends the run non-zero, naming it:
#   - no-entry-before-a-pull-request: each issue's gate opens into implementing while the store
#     holds no pull request of its tasks, and the daemon writes no phase-entry line for it;
#   - failed-claim-hold: on the first issue, whose implementer's step opened its pull request, the
#     reviewer's process is reported gone and every relaunch of it refused until its claim fails;
#     the daemon holds the issue from reviewing and writes one phase-entry line, stamped with the
#     time of its line `workflow: a phase is held`, held from reviewing, with no entry, whose keys
#     equal the record read back, that pull request among them;
#   - stop-task-hold: on the second issue, in reviewing on the same plan, the architect stops task a
#     with stop_task; the daemon writes one phase-entry line, stamped with the time of its line
#     `workflow: a task is stopped`, held from reviewing, with no entry, whose keys equal the record
#     read back;
#   - replacement-first-step: the architect gives a later version of the second issue's plan whose
#     one task b replaces the stopped task a; b starts at its first step, and the daemon writes one
#     phase-entry line for that move, implementing from held with the implementer's entry, whose
#     pull request keys equal what the store's PullRequestOfTask answers for task b once the move
#     committed, or are absent where it answers none.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/phase-entry-holds.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension, which Dispatch's migrations
# create) and drops it on exit. That server must be this machine's: prerequisites reads the DSN
# with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. This script starts no
# database. The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one
# installed with `go install`. PHASE_ENTRY_HOLDS_EVIDENCE_DIR (default a fresh directory under
# TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the nats-server's log,
# the daemon's, Dispatch's (dispatch.log) and the driver's output. Nothing reaches github.com or a
# deployed Dispatch. The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'phase entry holds' phase-entry-holds TestPhaseEntryHoldsLive "${PHASE_ENTRY_HOLDS_EVIDENCE_DIR:-}"
