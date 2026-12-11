#!/usr/bin/env bash
# The real-process proof that a worker which acknowledges prompts and neither answers them nor
# takes a turn is retired, relaunched on its session and, at the retirement bound, stopped, and
# that an answer and a started turn each end its run of silent prompt failures. The backend is the
# daemon package's idle rig: its Kubernetes API stand-in under the real Sandbox runtime, the real
# daemon `run` over an isolated PostgreSQL and NATS with prompt_failure_limit 3 and
# prompt_retire_limit 2, its real clock and timers, one real single-role `launcher.Run` per role of
# each pod, the launch adapter (which puts a directory of the run's own in front of each pod path of
# the start command and execs the real `legion worker-shim` built from this checkout), and a
# scripted agent the shim starts as its Oh My Pi (packages/daemon/internal/daemon/testdata/
# silent-worker-agent), whose every answer to a prompt, and every turn, the driver gives
# (packages/daemon/internal/daemon/silent_worker_stopped_live_test.go, which this script builds with
# `-tags e2e`). Only the agent's inputs to the protocol are scripted: nothing hooks the daemon's
# budgets, timers or launches. The driver sets worker_rpc_timeout_seconds, probe_interval_seconds
# and worker_wakes_per_minute for the run and prints each value it sets. Four rows, each on a claim
# of its own issue, each printing `== <row>`, what it read and `ok <row>`, or
# `FAIL <row> at <checkpoints>`; each runs on its own, so one that fails does not keep the next from
# running, and the run fails when any row failed:
#
#   silent-retire     three silent prompts retire the process and relaunch its session (0/0, 1/0,
#                     2/0, then 0/1 failures/retirements); three more fail the claim at the
#                     retirement bound, and nothing is relaunched after it
#   answer-between    a refusal at 2 failures reads 0/0 on the same process, and only the third
#                     silent prompt after it retires; a refusal at 1/1 reads 0/1 on the same
#                     process, and only the third silent prompt after it fails the claim; no turn
#                     starts in the row
#   task-turn-resets  a turn that takes the task, its charged prompt outstanding, reads 0/0 from
#                     1/1 while it runs; the next task retires its process only at its third
#                     silent prompt
#   own-turn-resets   a turn of the agent's own, with no prompt outstanding, reads 0/0 from 0/1
#                     while it runs and leaves the task unconfirmed; the task, sent again, retires
#                     its process only at its third silent prompt, and the claim does not fail
#
# MEASURED-DURATION: the whole job and the driver on a GitHub-hosted runner, measured at the head
# that first passed; its row in .github/e2e-scripts.json gives it 30 minutes.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later, awk, bash, node and
# python3; a role's PATH is the adapter's directory and then the image's, so where node or jj is in
# none of the image's directories (/opt/legion/bin, /opt/omp/bin, /opt/codegraph/bin,
# /usr/local/bin, /usr/bin and /bin) the driver links the run's own into the adapter's directory, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/silent-worker-stopped.sh
# It needs no Oh My Pi and no bun. LEGION_TEST_PG_DSN is required and names the PostgreSQL the
# daemon migrates and runs on, on a loopback host (lib/live-daemon-proof.sh refuses any other with
# exit 2). The rig's NATS is internal/testnats's, which holds the server to nats-server 2.15.3 or
# later: on a host with Docker it starts testnats.Image, and elsewhere both LEGION_TEST_NATS_URL and
# LEGION_TEST_NATS_MONITOR_URL name a server of 2.15.3 or later. The nats-server
# lib/live-daemon-proof.sh starts for its own broker check is not the rig's. The run's work
# directory, TMPDIR for the driver, must be outside /legion, /opt/legion and /var/run/legion: the
# launch adapter moves every path under those, and the driver refuses to start where its own files
# would be one (newLaunchAdapterRig). SILENT_WORKER_STOPPED_EVIDENCE_DIR (default a fresh directory
# under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the driver's
# output, the daemon's log, the launch adapter's redacted diff of every launch (launch-adapter/) and
# the scripted agent's every report with the driver's every answer (agent-reports.json). The run
# around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'silent worker stopped' silent-worker-stopped \
  TestASilentWorkerIsRetiredRelaunchedAndStoppedLive \
  "${SILENT_WORKER_STOPPED_EVIDENCE_DIR:-}" 25m
