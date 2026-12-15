#!/usr/bin/env bash
# The live proof of the rig's cleanup order (packages/daemon/internal/daemon/RIG.md, "Starting the
# rig in Go"): a cleanup a proof gives r.cleanupAfterPanes runs only once the rig's runtime has
# stopped every pane, so a server in front of the daemon that holds a pane's request never holds
# the teardown. The driver is packages/daemon/internal/daemon/rig_cleanup_live_test.go, which this
# script builds with `-tags e2e` and runs on lib/live-rig.sh's run: the whole daemon, booted by the
# function `legion start` calls over a real PostgreSQL, the Envoy listener release production pins,
# a real nats-server with the grants production renders, and one implementer claim, a real
# `legion worker-shim` around a real Oh My Pi with this checkout's two plugins, which reaches the
# daemon through a proxy of the driver's own. The proxy holds the worker's ready request
# unanswered, so no model turn runs; its cleanup, given to r.cleanupAfterPanes, fails the test
# when the worker is still running.
#
# Around it, lib/live-rig.sh's checks: prerequisites, pinned-listener (the listener's build and the
# grants), driver, proof and, after the driver exits, teardown, which reads that no process of the
# run is left. A run that passes ends with the line
#   rig cleanup order e2e: PASS in <n>s (evidence: <dir>)
# and every other run with `rig cleanup order e2e: FAIL at <check> after <n>s (evidence: <dir>)`.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk, tar, python3 and bun, after `bun install --frozen-lockfile` at the
# checkout's root, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/live-rig-cleanup-order.sh
# Its inputs:
#   LEGION_TEST_PG_DSN                    required: the PostgreSQL the daemon migrates and runs on,
#                                         on a loopback host (refused with exit 2 otherwise); this
#                                         script starts none and prints none of it.
#   LEGION_OMP_PATH                       required: the Oh My Pi the pane runs, an executable.
#   LEGION_E2E_NATS_BIN                   the nats-server to run; when unset, the run installs
#                                         lib/live-daemon-proof.sh's pin with `go install`.
#   LIVE_RIG_CLEANUP_ORDER_EVIDENCE_DIR   the evidence directory, kept and printed (default a fresh
#                                         one under TMPDIR, or /tmp when it is unset);
#                                         lib/live-rig.sh names its files.
#   LIVE_RIG_TEST_TIMEOUT                 the driver's -test.timeout (default 90m).
# The pane takes the driver's stand-in model, so a run that names a model key is refused with
# exit 2. The run fetches the two pinned commits from the checkout's git when it holds them, else
# from the public repository, into a git repository of its own, and writes nothing to the
# checkout's git. It needs no kube context, no tmux and no container: the pane is a child process
# group of the driver. It takes no argument.
set -euo pipefail
# The run's shell is a child subreaper, so every process the run starts stays below it
# (lib/subreaper.sh).
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ $# -gt 0 ]; then
  echo "live-rig-cleanup-order.sh takes no argument; got: $*" >&2
  exit 2
fi

live_rig_proof 'rig cleanup order' rig-cleanup-order '^TestTheRigStopsWorkersBeforeItsDaemonProxy$' "${LIVE_RIG_CLEANUP_ORDER_EVIDENCE_DIR:-}" pass standin
