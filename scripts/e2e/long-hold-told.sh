#!/usr/bin/env bash
# The live proof that a phase task held behind another claim's turn for more than ten minutes is
# told to its issue's architect once, and a shorter hold to nobody. The whole daemon is booted by
# the function `legion start` calls, over a real PostgreSQL and a real nats-server, and four real
# `omp --mode rpc` panes run under it — the real `legion worker-shim`, this checkout's `legion`,
# and this checkout's @sjawhar/pi-envoy and @sjawhar/pi-legion in an Oh My Pi profile of the run's
# own — against four HTTP model stand-ins of the driver's own, over two issues. Each pane works a
# real jj workspace, added to a clone the driver makes, as a pod's is, and the runtime has the
# pane's own shim adopt it over the claim's worker stream, as the tmux runtime does. In each of the
# two checks an issue's implementer runs a turn whose request its stand-in keeps open, and the
# tester's phase task waits behind that turn, on the daemon's real clock: `short-hold-quiet`, the
# turn runs on for three minutes from the daemon's first hold record, then ends, and the daemon
# has written no `supervise: a phase task has waited more than 10 minutes behind another claim of
# its issue in a turn; the issue's architect is told` and told the issue's architect no
# `worker-stalled` notice of the hold, before the end or after it, while the tester's task is sent
# at the next sweep; and `long-hold-told`, the turn runs on until more than ten minutes have passed
# since the first hold record, the daemon writes that Warn line once, naming the tester, the
# implementer and the turn that holds the task, and the architect is told one notice naming the
# tester, its task and the implementer, while the turn still runs; two more decisions that hold the
# task add neither, and once the turn ends the tester's task is sent at the next sweep and the
# counts stay at one (packages/daemon/internal/daemon/long_hold_told_live_test.go, which this
# script builds with `-tags e2e`, and packages/daemon/internal/daemon/localruntime_live_test.go,
# the runtime that starts a pane with no tmux). A request the stand-in keeps open is a valid
# Anthropic stream, message_start and then a ping every 15 s. The measurement on 2026-12-11 used
# github:cybermonklabs/oh-my-pi@18.18.6-sami.20261209-063202, archive sha256
# 24648f638424fa30434a5c8ee8bbec5fd9525f885e9bd70764e4acfd24537bf1.
# The build pinned now is unmeasured; each check verifies stream-open on the build its run
# installs (scripts/e2e/docs/long-hold-told.md records the measurement). Each check prints
# `== <name>`, what it observed and `ok <name>`; a check that fails prints
# `FAIL <name> at <assertion>` instead and the next check still runs, and
# the run ends non-zero.
#
# The whole job took 18 min 45 s measured on a GitHub-hosted runner, the proof 825 s of it; its
# row in .github/e2e-scripts.json gives it 40 minutes, and the driver runs under a 35-minute
# deadline. Four panes each start Oh My Pi once, each tester's pane only once its check has the
# implementer in a turn; the first check holds its tester's task for three minutes and the second
# for more than ten, by the real clock.
#
# Run it from a checkout on a Linux host with go, git, jj (the worker image's, which
# packages/daemon/docker/worker.Dockerfile's ARG JJ_TOOL names: the adoption reads jj's debug
# output, and the daemon's boot refuses to start without jj), awk, bash, tar, bun and python3, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/long-hold-told.sh
# LEGION_OMP_PATH is required and names the Oh My Pi every pane runs, an absolute executable: this
# proof launches real agents, and no pin is guessed for it. The driver prints which build it ran.
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything.
# The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned
# one this script installs with `go install` into a GOBIN of its own, started with JetStream on a
# port of the run's own and stopped on any exit. LONG_HOLD_TOLD_EVIDENCE_DIR (default a fresh
# directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the
# nats-server's log, the daemon's own, each pane's output and the driver's output. The run's work
# directory, the driver binary and the clones among it, is under TMPDIR too, since a pod's own disk
# is small and its TMPDIR names the issue's volume, and each pane's workspace is in the daemon's
# state directory, which the driver makes as short as a unix socket's path needs. The driver
# builds `legion` and packs the two plugins from this checkout itself, so it needs bun and the
# repository's node_modules. It needs no kube context and no tmux — the panes are child process
# groups of the driver — so it runs in a Legion pod and on a devbox alike, and e2e.yaml runs it on
# a GitHub-hosted runner. The run around the driver is lib/live-daemon-proof.sh's, which
# adoption-delivery.sh and turn-hold-delivery.sh make too.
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
live_daemon_proof 'long hold told' long-hold-told \
  TestALongHoldTellsTheArchitectOnceLive \
  "${LONG_HOLD_TOLD_EVIDENCE_DIR:-}" 35m
