#!/usr/bin/env bash
# Prove one key at two steps keeps one agent and session, and an unkeyed later step
# runs a second agent in its own session. The owner plans are
# `implementer:a reviewer implementer:a` and `implementer reviewer implementer`.
# TestAgentsLive drives the real daemon and Dispatch, then reads `dispatch steps`
# as a person. Each check prints == <name>, observations, then ok <name> or FAIL <name>:
# - role-two-times: a failed review returns to step 1 in the same implementer session;
#   after approval step 3 runs there too, naming steps 1 and 2's reports;
# - second-agent: step 3 and retro run as implementer-2, launched once with no resumed
#   session; step records and the CLI name three agents in distinct sessions.
# GitHub and runtime are fakes. This proves neither real pod slots nor model conversations.
# Run on Linux with go, git, jj >= 0.38, bun after bun install, awk and python3:
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<db>?sslmode=disable bash scripts/e2e/agents.sh
# The PostgreSQL must be loopback and support pgvector; its role must create/drop databases.
# Dispatch uses its own database and drops it on exit. No deployed service is reached.
# The shared driver starts a private JetStream nats-server (LEGION_E2E_NATS_BIN or the
# pinned go install), builds Dispatch and the e2e test driver, and runs the two checks.
# AGENTS_EVIDENCE_DIR defaults to a fresh directory under TMPDIR and is kept and printed;
# it holds the transcript, broker, daemon and Dispatch logs, and driver output.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'agents' agents TestAgentsLive "${AGENTS_EVIDENCE_DIR:-}"
