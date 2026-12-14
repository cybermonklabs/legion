#!/usr/bin/env bash
# The live proof that the owning architect's done on a merged child whose task is stopped stands
# that child in verifying at its merge, and that nothing else changes. Seven scenarios, each a
# subtest of its own on a child of its own under one root, in one booted daemon: (a) a child at
# admitted with no hold, its task stopped before its first step, whose own pull request merged, stands in verifying at status
# testing and generation 1, with its stored wait, in the move its architect's done makes, as GET
# /legion/v1/state shows; (b) such a child whose one check has a pass then closes on its checks and
# reaches done, written by the daemon alone; (c) one whose check has no result stays in verifying,
# and the close-wait.md the daemon uploads names that check; (e) after Dispatch's echo of each
# status write the daemon posted for such a child it still stands in verifying at generation 1,
# with no re-entry, and Dispatch shows testing; (g) where Dispatch refuses the first status write
# the daemon posts for such a child after the done once, 409 ISSUE_CHANGED, as it does where an
# event that changes no status lands between the write's read and the write, after the daemon's
# retry and Dispatch's echoes Dispatch shows the child at testing, not done, and it stands in
# verifying at generation 1, the refusal made; (d) a stopped child whose pull request merges with
# no done stays at its phase, status and generation, and the daemon posts no status for it; and
# (f) a running child whose pull request merged before it reached merging has its architect's done
# set back: the daemon writes its earlier status back, and it stays implementing, never in
# verifying, after Dispatch's echoes too. The whole daemon is booted by the function `legion start`
# calls, over a real PostgreSQL and a real nats-server, and driven only through Dispatch's and
# GitHub's envelopes on the ENVOY_NOTIFICATIONS stream and the daemon's own HTTP routes; every
# scenario is read back from GET /legion/v1/state and from what the daemon wrote to the Dispatch
# stand-in (packages/daemon/internal/daemon/held_merge_close_live_test.go, which this script builds
# with `-tags e2e`). Each scenario prints `== <subtest>`, what it drove and read back, and
# `ok <subtest>`, or `FAIL <subtest> at <assertion>`, and the next scenario still runs; any that
# fails ends the run non-zero.
#
# Run it from a checkout on a Linux host with go, awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/held-merge-close.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. The broker is the run's own: a
# nats-server from LEGION_E2E_NATS_BIN, or the pinned one this script installs with `go install`
# into a GOBIN of its own, started with JetStream on a port of the run's own and stopped on any
# exit. HELD_MERGE_CLOSE_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is
# unset, kept and printed) keeps the transcript, the nats-server's log, the daemon's own and the
# driver's output. It needs no kube context, no tmux, no agent and no GitHub, so it runs in a
# Legion pod, in CI and on a devbox alike.
#
# Its negative controls run this script, with the same driver, at a pushed scratch commit whose
# daemon files other than tests are another commit's. At the merge base's daemon code, which sets
# the done back over a child its merge moved nowhere, (a), (b), (c), (e) and (g) each fail at an
# assertion of their own, and (d) and (f) pass. At the daemon code whose set-back of the done is
# queued at the stopped child's todo ahead of the move into verifying, (e) fails at
# e-verifying-after-the-echoes: Dispatch's echo of that todo runs the child again at a new
# generation. At the daemon code whose status write, refused ISSUE_CHANGED and read again at the
# done it observed, finishes without writing, (g) fails at g-dispatch-shows-testing: Dispatch is
# left at the done. With a plant that lets the owning architect's done stand on a merged child
# whose task is not stopped, (f) fails at f-set-back. The run around the driver is
# lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'held merge close' held-merge-close TestHeldMergeCloseLive \
  "${HELD_MERGE_CLOSE_EVIDENCE_DIR:-}"
