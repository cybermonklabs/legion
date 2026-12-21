#!/usr/bin/env bash
# The live proof that a tester's failure of work already on main stands (INFRA-3570 spec v129 R7,
# the contract entry 20261219222820 failed-inputs-on-main-stand), through the daemon's real
# completion route. Each of its three cases boots the whole daemon: the seeded implementer
# completes implementing at the proof's head, which hands testing to the tester, and the tester
# registers and takes its testing task. In the two cases on main, GitHub's merge of the issue's own
# pull request at that head reaches the daemon while the tester tests; the tester's failing
# completion over POST /legion/v1/handoff/complete, naming that head (`on-main-naming-its-commit`)
# or no commit (`on-main-naming-no-commit`), is then answered 200, never 409
# FAILED_INPUTS_ON_MAIN: the issue holds one defect of kind defect at the tester, at that head (for
# no commit, the merged pull request's head), whose text names the task and holds the report's
# record and summary; the tester's phases row is linked to it (phases.main_failure_defect_id) and
# the loader reads that link; the tester's run ends and its step record says failed; the
# architect is told (defect-reported); and the task goes on as after a pass, the issue in
# reviewing and the reviewer sent its review task. In the control
# (`control-pull-request-open`) the pull request is open: the same failure is answered 200, records
# no defect, and the work goes back to the implementer, who is sent its implementing task again.
# The whole daemon is booted by the function `legion start` calls, over a real PostgreSQL and a
# real nats-server, and driven only through GitHub envelopes on the ENVOY_NOTIFICATIONS stream, the
# daemon's own HTTP routes and its worker stream, which the driver speaks as `legion worker-shim`
# does; the defects, the tester's phases row and run, and the pull request's row are read from the
# daemon's own store, which no route shows whole
# (packages/daemon/internal/daemon/failure_on_main_live_test.go, which this script builds with
# `-tags e2e`). Each check prints `== <name>`, what it observed and `ok <name>`; the first that fails
# ends the run non-zero, naming it.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/failure-on-main-stands.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on, on a
# loopback host (prerequisites refuses any other with exit 2, before it builds or starts
# anything); this script starts none. The broker is the run's own: a nats-server from
# LEGION_E2E_NATS_BIN, or the pinned one this script builds into a directory of its own, started
# with JetStream on a port of the run's own and stopped on any exit.
# FAILURE_ON_MAIN_STANDS_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# keeps the transcript, the nats-server's log and each case's daemon log, in a directory named for
# the case. It needs no kube context, no tmux and no agent. The run around the driver is
# lib/live-daemon-proof.sh's, which behind-entry-fence.sh makes too.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'failure on main stands' failure-on-main-stands TestATesterFailureOfWorkOnMainStandsThroughTheCompletionRouteLive \
  "${FAILURE_ON_MAIN_STANDS_EVIDENCE_DIR:-}"
