#!/usr/bin/env bash
# The live proof that one role at two steps of one key is one agent in one session, and that a
# second agent of one role, at a step with no key, is an agent in a session of its own: the owner
# of one issue gives the steps `implementer:a reviewer implementer:a`, the owner of another
# `implementer reviewer implementer`, and a person reads with the real `dispatch` CLI which agent
# ran each step. The driver (packages/daemon/internal/daemon/agents_live_test.go, which this script
# builds with `-tags e2e`) builds and starts the real Dispatch server from this checkout's
# packages/envoy on a database of its own, boots the whole daemon with dispatch_url at it over two
# issues of one project, walks each plan to done, and drives the real `dispatch` CLI
# (packages/envoy-client/bin/dispatch.ts under bun) as a person of the project. GitHub is a fake API
# the daemon reads on its own, and each pane is the driver's over the package's fake runtime, so the
# proof shows no real pod slot and no real model's conversation. Each check prints `== <name>`,
# what it observed and one line `ok <name>` or `FAIL <name>`; the first that fails ends the run
# non-zero, naming it:
#   - role-two-times: the plan `implementer:a reviewer implementer:a`; the reviewer requests changes
#     once, and the task returns to step 1 in the implementer's session; after the approval, step 3
#     runs in that same session, its task naming the reports of steps 1 and 2; the step records name
#     one agent and one session for each run of steps 1 and 3 and another for step 2, and
#     `dispatch steps --issue <KEY>` prints the same agents;
#   - second-agent: the plan `implementer reviewer implementer`; after the approval, step 3 runs in
#     `…-implementer-2`, the second agent of the role implementer, launched once as implementer and
#     resuming no session, its task naming the reports of steps 1 and 2, and that agent runs the
#     retro; the step records name three agents, each in a session of its own, and
#     `dispatch steps --issue <KEY>` prints the same agents.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/agents.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension) and drops it on exit. That
# server must be this machine's: prerequisites refuses a host that is not 127.0.0.1, localhost or
# ::1 with exit 2, before it builds or starts anything. This script starts no database. The broker
# is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one installed with
# `go install`. AGENTS_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is
# unset, kept and printed) keeps the transcript, the nats-server's log, the daemon's, Dispatch's
# (dispatch.log) and the driver's output. Nothing reaches github.com or a deployed Dispatch. A run
# takes two to five minutes, most of it building Dispatch and the driver. The run around the driver
# is lib/live-daemon-proof.sh's.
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
live_daemon_proof 'agents' agents TestAgentsLive "${AGENTS_EVIDENCE_DIR:-}"
