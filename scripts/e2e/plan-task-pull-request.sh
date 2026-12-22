#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
require_dispatch_cli

# The manifest of the reader release before plan_task.pull_request's first writer, taken whole
# from its commit rather than projected from this one: a projection would have to drop every
# later element, choice, parent and target the manifest gains, as pmdoc's own does.
reader_commit=0f9b11c9623e44c0b8078df5476104ff74cd515b
manifest_path=packages/envoy/internal/dispatch/pmdoc/schema/blocks.json

begin control-dispatch
require_test_pg_dsn go git jq awk python3
check_jj
scratch=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-pr-task-control.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
scratch=$(cd "$scratch" && pwd)
writer=$(jq -er '
  .types[] | select(.name == "plan_task") | .attributes.pull_request
  | select(.creatable_since > (.since // 1)) | .creatable_since
' "$root/$manifest_path") || fail "the manifest must declare a reader version before the first writer of plan_task.pull_request"
fetch_base_commit "$root" "$reader_commit" || fail "fetch the reader commit $reader_commit from origin"
git -C "$root" show "$reader_commit:$manifest_path" > "$scratch/blocks.json" ||
  fail "read $manifest_path at $reader_commit"
version=$(jq -er .version "$scratch/blocks.json") || fail "read the reader manifest's version"
[ "$version" -eq $((writer - 1)) ] ||
  fail "the reader manifest at $reader_commit serves schema $version; the first writer is $writer"
jq -n --arg source "$root/$manifest_path" --arg replacement "$scratch/blocks.json" \
  '{Replace: {($source): $replacement}}' > "$scratch/overlay.json"
go -C "$root/packages/envoy" build -tags testhooks -overlay "$scratch/overlay.json" \
  -o "$scratch/dispatch" ./cmd/dispatch || fail "build the control Dispatch at schema $version"
note "built the control Dispatch with the schema-$version manifest of $reader_commit; plan_task.pull_request first writable at $writer"
pass

export LEGION_E2E_PR_TASK_CONTROL_DISPATCH="$scratch/dispatch"
export LEGION_E2E_PR_TASK_WRITER_VERSION="$writer"
(live_daemon_proof 'plan task pull request' plan-task-pull-request TestPlanTaskPullRequestLive \
  "${PLAN_TASK_PULL_REQUEST_EVIDENCE_DIR:-}")
