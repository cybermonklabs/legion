#!/usr/bin/env bash
# The live proof that the daemon starts a reviewer again at the head its pull request moved to
# before it sends the reviewer its next task (check c53-review-workspace's daemon arm): the driver
# (packages/daemon/internal/daemon/review_head_relaunch_live_test.go, which this script builds with
# `-tags e2e`) runs on review-range.sh's rig. It builds and starts the real Dispatch server from
# this checkout's packages/envoy on a database of its own, boots the whole daemon with dispatch_url
# at it, writes each role's handoff with the real `dispatch` CLI (packages/envoy-client/bin/
# dispatch.ts under bun, as each claim's registered session), completes each phase through the
# daemon's POST /legion/v1/handoff/complete, and publishes the review App's review, the
# implementer's push and GitHub's synchronize as Envoy relays GitHub's webhooks. Each launch is the
# fake runtime's, which records the spec the daemon handed it; the reviewer's launch head is that
# spec's ReviewHead, which tmux and the Sandbox runtime hand the process as LEGION_REVIEW_HEAD, and
# claims.review_launch_head at that launch's generation. Each check reads the task the daemon
# prompted a launch's shim with. Each check prints `== <name>`, what it observed and `ok <name>`;
# the first that fails ends the run non-zero, naming it:
#   - round-1-launches-the-reviewer-at-the-first-head: an issue the tester passes reaches
#     reviewing; its reviewer is launched at the pull request's head H1 on the base tip GitHub
#     answers, claims.review_launch_head is H1 at that launch's generation, which the daemon's
#     state names, and the reviewing task holds `Recorded review head: H1.` just before its two
#     closing sentences;
#   - round-2-relaunches-the-reviewer-at-the-moved-head: the reviewer requests changes at H1, the
#     implementer pushes H2 and completes at it, and the tester passes; the reviewer is launched
#     again, at a higher generation, on the session its first launch registered, at H2, and the
#     reviewing task of round 2 holds `Recorded review head: H2.` and reaches that launch's shim
#     alone: the shim launched at H1 is sent nothing after its task of round 1;
#   - a-send-at-the-same-head-relaunches-nothing: the reviewer's turn ends and the operator's
#     `legion claims deliver` sends it a task while the record still holds H2; the task reaches
#     the same shim, names H2, and for 3 s no launch follows, the generation unchanged;
#   - control-a-held-head-relaunches-nothing: on a second issue, the same rounds with no push, the
#     implementer completing at H1; the reviewing task of round 2 reaches the shim launched at H1
#     in round 1, names H1, and no launch follows. The second check is this walk with the push.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/review-head-relaunch.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension, which Dispatch's migrations
# create) and drops it on exit. That server must be this machine's: prerequisites reads the DSN
# with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. This script starts no
# database. The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one
# installed with `go install`. REVIEW_HEAD_RELAUNCH_EVIDENCE_DIR (default a fresh directory under
# TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the nats-server's log,
# the daemon's, Dispatch's (dispatch.log) and the driver's output. Nothing reaches github.com or a
# deployed Dispatch. The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
command -v bun >/dev/null || {
  echo "FAIL prerequisites: bun is not on PATH; the dispatch CLI the proof drives runs under it" >&2
  exit 1
}
[ -d "$root/node_modules" ] || {
  echo "FAIL prerequisites: $root/node_modules is missing; run \`bun install\` at the checkout's root first" >&2
  exit 1
}
# The driver binary runs from this directory, not the package's, so it is told the checkout it
# builds Dispatch from and runs the CLI out of.
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'review head relaunch' review-head-relaunch TestReviewHeadRelaunchLive \
  "${REVIEW_HEAD_RELAUNCH_EVIDENCE_DIR:-}"
