#!/usr/bin/env bash
# The live proof that register_plan reads a converted issue's plan.md from its tree and
# legion-plan.md from its document version. The driver (TestPlanTreeReadLive, built with
# -tags e2e) boots the whole daemon from this checkout, a real Dispatch server and a real
# dispatch CLI. It prints what each check observed between `== <name>` and `ok <name>` or
# `FAIL <name>`:
#   - issue-converted: the first issue's plan tree reads converted: true, and after its
#     owner uploads plan.md with `dispatch artifact`, the issue read names a plan query.
#   - plan-written: the plan query names the id of the uploaded plan.md.
#   - tree-read: before the gate opens, register_plan takes only task a with steps implementer
#     and reviewer. A PLAN_REFUSED reason of QUERY_VERSION_NOT_RECORDED permits retries once
#     per second for 30 seconds. The daemon logs read=tree. The stored task's text equals
#     the body from the document version, and the store has no task for child block a1.
#   - document-read: the second issue's owner uploads the same plan as legion-plan.md.
#     The daemon logs read=document and takes only a, with the same steps and stored text.
#
# Run on Linux with Go, Git, jj (0.38 or later), Bun, awk, Python 3 and libpq, as:
#   PLAN_TREE_DISPATCH_ROOT=/path/to/dispatch-checkout \
#   LEGION_TEST_PG_DSN='postgres://user@127.0.0.1:5432/database?sslmode=disable' \
#     bash scripts/e2e/plan-tree-read.sh
# PLAN_TREE_DISPATCH_ROOT defaults to this checkout. Until #4180 is on main, name a checkout
# of legion/INFRA-1253. Run `bun install` there first. The driver builds Dispatch and runs
# the CLI from that checkout, not necessarily the checkout that builds the daemon.
# LEGION_TEST_PG_DSN is required and must name a loopback PostgreSQL with pgvector and a role
# that can create and drop databases. The script starts no database. It uses LEGION_E2E_NATS_BIN
# or installs the pinned nats-server. PLAN_TREE_READ_EVIDENCE_DIR keeps the transcript and the
# daemon, Dispatch, broker and driver logs. By default the script keeps and prints a fresh
# evidence directory under TMPDIR (or /tmp). Nothing reaches GitHub or deployed Dispatch.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
dispatch_root=${PLAN_TREE_DISPATCH_ROOT:-$root}
if [[ ! -f "$dispatch_root/packages/envoy/go.mod" ]]; then
  echo "FAIL prerequisites: $dispatch_root/packages/envoy/go.mod is missing; set PLAN_TREE_DISPATCH_ROOT to the Dispatch checkout" >&2
  exit 1
fi
dispatch_root=$(cd -- "$dispatch_root" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# The helper checks the Dispatch checkout and exports LEGION_E2E_REPO_ROOT. Keep the driver root.
root=$dispatch_root require_dispatch_cli
live_daemon_proof 'plan tree read' plan-tree-read TestPlanTreeReadLive "${PLAN_TREE_READ_EVIDENCE_DIR:-}"
