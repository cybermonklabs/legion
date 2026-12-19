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
# and worker_wakes_per_minute for the run and prints each value it sets. A task keeps one delivery
# id, and the shim answers every send of a task after the one the agent acknowledged from its
# record, so the driver reads the first send to each process at its arrival and every later charge
# from the daemon. Four rows, each on a claim of its own issue, each printing `== <row>`, what it
# read and `ok <row>`, or `FAIL <row> at <checkpoints>`; each runs on its own, so one that fails
# does not keep the next from running, and the run fails when any row failed:
#
#   silent-retire     three silent charges retire the process and relaunch its session (0/0 at
#                     the send, 1/0 and 2/0 at the charges, then 0/1 failures/retirements); three
#                     more fail the claim at the retirement bound, and nothing is relaunched after it
#   answer-between    the prompt's result with no turn run, at 2 failures, reads 0/0 at the next
#                     send on the same process, and only the third silent charge after it retires;
#                     the same answer at 1/1 reads 0/1 at the next send on the same process, and
#                     only the third silent charge after it fails the claim; no turn starts in the
#                     row
#   task-turn-resets  the late turn of the acknowledged prompt, its charge read at 1/1, reads 0/0
#                     while it runs; the next task retires its process only at its third silent
#                     charge
#   own-turn-resets   a turn of the agent's own, with no prompt outstanding, reads 0/0 from 0/1
#                     while it runs and leaves the task unconfirmed; the task, sent again, retires
#                     its process only at its third silent charge, and the claim does not fail
#
# The whole job took 11 min 29 s measured on a GitHub-hosted runner, the proof 405 s of it, before
# the rows read one delivery id per task, each row waiting out as many charges as it does now; its
# row in .github/e2e-scripts.json gives it 30 minutes.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later, awk, bash, node and
# python3; a role's PATH is the adapter's directory and then the image's, so where node or jj is in
# none of the image's directories (/opt/legion/bin, /opt/omp/bin, /opt/codegraph/bin,
# /usr/local/bin, /usr/bin and /bin) the driver links the run's own into the adapter's directory, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/silent-worker-stopped.sh
# It needs no Oh My Pi and no bun. LEGION_TEST_PG_DSN is required and names the PostgreSQL the
# daemon migrates and runs on, on a loopback host (lib/live-daemon-proof.sh refuses any other with
# exit 2). lib/live-daemon-proof.sh starts the run's nats-server with JetStream and HTTP
# monitoring, by default nats-server v2.15.4. It gives the driver that server's client and
# monitoring endpoints in LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL, so
# internal/testnats lends the rig the same server (2.15.3 or later), with no Docker or separate
# broker. The helper stops the server when the run ends. The run's work directory, TMPDIR for the
# driver, must be outside /legion, /opt/legion and /var/run/legion: the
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
