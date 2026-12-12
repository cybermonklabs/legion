#!/usr/bin/env bash
# Prove one key keeps one claim and session across steps and roles, and an unkeyed
# later step runs its own agent. The owner plans cover repeated implementer steps,
# a second unkeyed implementer, implementer:a tester:a reviewer and its unkeyed control.
# TestAgentsLive drives the real daemon and Dispatch, then reads dispatch steps
# as a person. Each check prints == <name>, observations, then ok <name> or FAIL <name>:
# - role-two-times: a failed review returns to step 1 in the same implementer session;
#   after approval step 3 runs there too, naming steps 1 and 2's reports;
# - second-agent: step 3 and retro run as implementer-2, launched once with no resumed
#   session; step records and the CLI name three agents in distinct sessions.
# - one-key-two-roles: implementer:a tester:a reviewer keeps the implementer's claim
#   and session at the tester's step, then resumes it as implementer for retro;
# - control-no-key-on-step-2: implementer:a tester reviewer gives step 2 its own agent.
# GitHub and runtime are fakes. This proves neither real pod slots nor model conversations.
# Run on Linux with go, git, jj >= 0.38, bun after bun install, awk and python3:
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<db>?sslmode=disable bash scripts/e2e/agents.sh
# The PostgreSQL must be loopback and support pgvector; its role must create/drop databases.
# Dispatch uses its own database and drops it on exit. No deployed service is reached.
# The shared driver starts a private JetStream nats-server (LEGION_E2E_NATS_BIN or the
# pinned go install), builds Dispatch and the e2e test driver, and runs the four checks.
# AGENTS_EVIDENCE_DIR defaults to a fresh directory under TMPDIR and is kept and printed;
# it holds the transcript, broker, daemon and Dispatch logs, and driver output.
# AGENTS_CHECKS=one-key-two-roles (comma-separated exact names) runs only the checks it names,
# in the order above; unset or empty runs all four. A run that selects checks proves only those.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'agents' agents TestAgentsLive "${AGENTS_EVIDENCE_DIR:-}"
