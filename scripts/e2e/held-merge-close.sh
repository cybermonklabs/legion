#!/usr/bin/env bash
# The daemon verifies a merging child after its task's merge. Check normal verification,
# retry and echo handling, and that a merge leaves a stopped or implementing child in place.
#
# Run it from a checkout on a Linux host with go, awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/held-merge-close.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. The broker is the run's own: a
# nats-server from LEGION_E2E_NATS_BIN, or the pinned one this script builds into a directory
# of its own, started with JetStream on a port of the run's own and stopped on any
# exit. HELD_MERGE_CLOSE_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is
# unset, kept and printed) keeps the transcript, the nats-server's log, the daemon's own and the
# driver's output. It needs no kube context, no tmux, no agent and no GitHub, so it runs in a
# Legion pod, in CI and on a devbox alike.
#
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'held merge close' held-merge-close TestHeldMergeCloseLive \
  "${HELD_MERGE_CLOSE_EVIDENCE_DIR:-}"
