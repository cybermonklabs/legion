#!/usr/bin/env bash
# The live proof of branch preparation and handoff after a pull request merges. The driver
# (packages/daemon/internal/daemon/issue_branch_after_merge_live_test.go, which this script builds
# with `-tags e2e`) builds and starts the real Dispatch server from this checkout's packages/envoy
# on a database of its own, boots the whole daemon with dispatch_url at it over four issues of one
# project, and serves GitHub's acme/widgets as a real bare git repository.
# Each implementer's workspace is a colocated jj clone of that
# repository, and each completion is the `legion` tool's handoff_complete with the implementer's
# report as the plugin makes it: scripts/e2e/issue-branch-after-merge.ts under bun,
# executePhaseOp with the real paneHandoffReport and findHandoffReport
# (packages/pi-shared/src/handoff-record.ts) as the implementer's session. Each check prints
# `== <name>`, what it drove and read back and `ok <name>`; the first that fails ends the run
# non-zero, naming it:
#   - arm-one-no-branch-after-own-merge-completion-at-merged-head-taken: an issue whose pull
#     request squash-merged into main and whose branch was deleted is given a plan and its gate
#     opens, which starts its task again; the delivered brief does not offer to recreate
#     legion/<KEY>, and origin still has no such branch. The implementer
#     stands on the merged head and refreshes jj's remote state, and the completion the real
#     findHandoffReport builds from a report naming that head carries the merged head and is
#     taken, the issue moving into testing;
#   - arm-two-merge-into-another-issue-refused: an issue whose pull request merged into another
#     issue's branch, which is no merge of the issue, keeps its own branch on origin at the merged
#     head; the brief still offers branch preparation, and the report the real reporter builds there carries that head,
#     and the daemon refuses it 409 HANDOFF_NO_PULL_REQUEST, the issue staying in implementing;
#   - arm-three-next-change-branch-at-base: a next change of an issue whose pull request merged into
#     main, its branch missing, is told how to prepare that branch. The driver runs the
#     agent's branch preparation and checks the branch and working copy start at main's head.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot and the
# workspaces need them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/issue-branch-after-merge.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension, which Dispatch's migrations
# create) and drops it on exit. That server must be this machine's: prerequisites reads the DSN
# with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything. This script starts no
# database. The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the one built
# at packages/envoy's pin. ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR (default a fresh directory
# under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the nats-server's
# log, the daemon's, Dispatch's (dispatch.log) and the driver's output. Nothing reaches github.com or
# a deployed Dispatch. The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
check=prerequisites
command -v git >/dev/null || fail "git is not on PATH; the driver builds origin's history and each workspace with it"
check_jj
live_daemon_proof 'issue branch after merge' issue-branch-after-merge TestIssueBranchAfterMergeLive \
  "${ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR:-}"
