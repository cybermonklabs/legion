#!/usr/bin/env bash
# The live proof that register_plan reads a converted issue's plan.md from its tree and a
# second issue's legion-plan.md from its document version. The driver (TestPlanTreeReadLive, built with
# -tags e2e) boots the whole daemon from this checkout, a real Dispatch server and a real
# dispatch CLI. It prints what each check observed between `== <name>` and `ok <name>` or
# `FAIL <name>`:
#   - issue-converted: the first issue reads converted: true. Its owner adds requirement r1
#     to its spec and uploads plan.md v1 with `dispatch artifact`. The issue names a plan query.
#   - plan-written: the plan query names the id of the uploaded plan.md.
#   - tree-read: before the gate opens, register_plan takes only task a with steps implementer
#     and reviewer from plan.md v1. Its stored text matches the document block. The store
#     has no task for child block a1.
#   - tree-parent-requirement: plan.md v2 keeps a at the top and records its parent as r1's reference.
#   - tree-needs-refused: plan.md v3 is refused with 409 PLAN_REFUSED because b needs a.
#   - tree-parent-heading-refused: plan.md v4 is refused with 409 PLAN_REFUSED. A reason names
#     a and its parent reference to the heading written in v3.
#   - tree-parent-other-document: register_plan takes the first issue's prose-only plan.md v5
#     from the tree. The store holds only task t from legion-plan.md v1, with its body and
#     the written parent reference to r1. Task t is top-level.
#   - tree-parent-spec-heading: register_plan takes the first issue's plan.md v6 from the tree.
#     The store holds only top-level task a and its written parent reference to a live spec heading.
#   - tree-parent-other-issue: register_plan takes the first issue's plan.md v7 from the tree.
#     The store holds only top-level task a and its written parent reference to a block of
#     the second issue's spec.
#   - document-read: legion-plan.md v1 produces only task a, with the same steps and stored text.
#   - document-needs-refused: legion-plan.md v2 has the task text of plan.md v3. Its 409 PLAN_REFUSED
#     gives the same reasons in the same order.
#
# The daemon logs read=tree for each given plan.md version and read=document for each given
# legion-plan.md version, even when it refuses a plan. For tree reads, QUERY_VERSION_NOT_RECORDED permits
# retries once per second for 30 seconds.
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
