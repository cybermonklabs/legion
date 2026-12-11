#!/usr/bin/env bash
# The live proof that a phase task reaches its role across the adoption of the working copy.
# The whole daemon is booted by the function `legion
# start` calls, over a real PostgreSQL and a real nats-server, and six real `omp --mode rpc` panes
# run under it — the real `legion worker-shim`, this checkout's `legion`, and this checkout's
# @sjawhar/pi-envoy and @sjawhar/pi-legion in an Oh My Pi profile of the run's own — against six
# HTTP model stand-ins of the driver's own, over four issues. Each pane works a real jj workspace,
# added to a clone the driver makes, as a pod's is, and the runtime has the pane's own shim adopt
# it over the claim's worker stream, as the tmux runtime does. Four checks: `stale-adopt`, a
# workspace another workspace made stale, with a changed tracked file and a new file no jj command
# recorded, is brought up to date with `jj workspace update-stale`, the phase task's prompt names
# the commit that holds the two edits, `jj status` there then exits 0 and names no stale working
# copy, and both edits are in that commit; `refused-adoption-resent`, a stale git index.lock in a
# workspace's git directory refuses the adoption more times than prompt_failure_limit, the claim
# keeps its launch and its generation and is charged nothing, the issue's architect gets one
# `worker-stalled` notice, and once the lock is removed the task reaches the stand-in at the
# daemon's next sweep with no message and no operator call; `ended-turn-holds-nothing`, the
# tester's phase task waits behind the implementer's turn on their shared workspace, and once that
# turn ends in a provider error (a 529) the tester's prompt reaches its stand-in at the next sweep,
# and the daemon has written no `supervise: a phase task has waited more than 10 minutes behind
# another claim of its issue in a turn; the issue's architect is told` for the issue and told its
# architect no `worker-stalled` notice of that hold;
# and `adopt-owner-only`, on a workspace an issue's implementer and planner share (the planner
# commits as the review App), the implementer's phase task makes the implement App the author of
# the undescribed working-copy change the driver authored, and then a planning task and an older
# daemon's update-round ask, each written to the store while the daemon is stopped and restored by
# its next boot, are dropped unsent, and the operator's message of no phase reaches the planner,
# each leaving that change undescribed and the implementer's with no adoption for the planner
# (packages/daemon/internal/daemon/adoption_delivery_live_test.go, which this script builds with
# `-tags e2e`, and packages/daemon/internal/daemon/localruntime_live_test.go, the runtime that
# starts a pane with no tmux). Each check prints `== <name>`, what it observed and `ok <name>`; a
# check that fails prints `FAIL <name> at <assertion>` instead and the next check still runs, and
# the run ends non-zero.
#
# The whole job of the three-check run, before `adopt-owner-only`, took 4 min 15 s measured on a
# GitHub-hosted runner, the driver 36.48 s of it; its row in .github/e2e-scripts.json gives it 25
# minutes. The driver waits out nothing of the provider-error ladder: the one 30 s rung the third
# check arms is what the tester's task must not wait for. Six panes each start Oh My Pi once, and
# the tester's pane starts only once the third check has the implementer in a turn; the fourth
# check boots the daemon twice more with every pane still running.
#
# Run it from a checkout on a Linux host with go, git, jj (the worker image's, which
# packages/daemon/docker/worker.Dockerfile's ARG JJ_TOOL names: the adoption reads jj's debug
# output, and the daemon's boot refuses to start without jj), awk, bash, tar, bun and python3, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/adoption-delivery.sh
# LEGION_OMP_PATH is required and names the Oh My Pi every pane runs, an absolute executable: this
# proof launches real agents, and no pin is guessed for it. The driver prints which build it ran.
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything.
# The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned
# one this script installs with `go install` into a GOBIN of its own, started with JetStream on a
# port of the run's own and stopped on any exit. ADOPTION_DELIVERY_EVIDENCE_DIR (default a fresh
# directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the
# nats-server's log, the daemon's own, each pane's output and the driver's output; the run's work
# directory, the driver binary and the clones among it, is under TMPDIR too, since a pod's own disk
# is small and its TMPDIR names the issue's volume, and each pane's workspace is in the daemon's
# state directory, which the driver makes as short as a unix socket's path needs. The driver
# builds `legion` and packs the two plugins from this checkout itself, so it needs bun and the
# repository's node_modules. It needs no kube context and no tmux — the panes are child process
# groups of the driver — so it runs in a Legion pod and on a devbox alike, and e2e.yaml runs it on
# a GitHub-hosted runner. The run around the driver is lib/live-daemon-proof.sh's, which
# provider-error-retry.sh makes too.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'adoption delivery' adoption-delivery \
  TestAPhaseTaskReachesItsRoleAcrossTheAdoptionLive \
  "${ADOPTION_DELIVERY_EVIDENCE_DIR:-}"
