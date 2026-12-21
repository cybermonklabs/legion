#!/usr/bin/env bash
# The live proof that the work of a phase entry reaches the worker that entry names
# (dispatch://INFRA-2800's R3, R4, R5, R6 and R9). The driver
# (packages/daemon/internal/daemon/phase_entry_converge_live_test.go, which this script builds with
# `-tags e2e`) boots the whole daemon on the PostgreSQL LEGION_TEST_PG_DSN names and the
# nats-server this run starts, holds it to six wakes a minute in bursts of one, and drives each
# role over the daemon's own worker stream as `legion worker-shim` does, taking each task the
# daemon publishes to the role's Envoy topic by writing the card of the message on that stream,
# as Oh My Pi does. Each check prints `== <name>`, what it observed and `ok <name>`; the first that
# fails ends the run non-zero, naming it:
#   - run one has three checks. The boot's implementer relaunch spends the wake burst. The
#     implementer takes and confirms its initial task from its card before completing, and keeps
#     that task's turn open. The tester's start waits for its paced launch with entry 1's task
#     queued, and the launch runs while the implementer's task turn keeps it unpublished.
#     The tester starts its own turn and moves back to implementing. The driver matches the
#     pending task to the raised entry and generation. It waits for that start row to be consumed
#     before taking the issue-lane advisory transaction lock. Under that lock, the
#     implementer's second push and completion create testing entry 2. The tester still holds
#     entry 1's task unconfirmed and undelivered, with ServingGeneration=0, phaseEntry=2 and
#     givenEntry=1. Its old-head completion is attributed to that held task and refused
#     409 HANDOFF_STALE_ENTRY, naming both entries and recording no verdict or handoff. Both turns
#     end under the lock, and both obsolete tasks must retire unsent before the lock is released.
#     Entry 2's task then reaches the same tester session and its completion is accepted.
#     The driver rejects the obsolete delivery ID. It never requires delivery of obsolete work.
#   - run two: the driver holds the advisory lock a lane takes before it claims a lifecycle row,
#     drives the reviewer's own backward move to implementing, which writes the implementer's next
#     start row, and deletes that row before any lane has run it; with no fact of the project
#     arriving after it, the daemon's own entry sweep publishes that entry's own task to the
#     implementer's live session. The sweep's period is a Go constant with a test override the
#     driver sets (convergeEntrySweep); the shipped binary keeps entrySweepInterval's minute;
#   - one read of GET /legion/v1/state, which carries the issue's `phaseEntry` and `givenEntry`.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/phase-entry-converge.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the run
# creates a database of its own there. That server must be this machine's: prerequisites reads the
# DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. This script starts no
# database and no container. The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN,
# or the one built at packages/envoy's pin. PHASE_ENTRY_CONVERGE_EVIDENCE_DIR (default a fresh
# directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the
# nats-server's log, the daemon's and the driver's output. Nothing reaches github.com or a deployed
# Dispatch: the run is self-contained. The proof itself waits out one paced launch, one outbox retry
# backoff and one sweep. The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'phase entry converge' phase-entry-converge TestAPhaseEntryConvergesOnARunningDaemonLive \
  "${PHASE_ENTRY_CONVERGE_EVIDENCE_DIR:-}"
