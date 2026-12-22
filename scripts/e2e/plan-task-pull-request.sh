#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli

begin control-dispatch
require_test_pg_dsn go git jq awk python3
check_jj
scratch=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-pr-task-control.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
scratch=$(cd "$scratch" && pwd)
manifest="$root/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"
writer=$(jq -er '
  .types[] | select(.name == "plan_task") | .attributes.pull_request
  | select(.creatable_since > (.since // 1)) | .creatable_since
' "$manifest") || fail "the manifest must declare a reader version before the first writer of plan_task.pull_request"
version=$((writer - 1))
jq --argjson version "$version" '
  .version = $version
  | .types |= map(
      select((.since // 1) <= $version)
      | .attributes |= with_entries(select((.value.since // 1) <= $version)))
' "$manifest" > "$scratch/blocks.json"
jq -n --arg source "$manifest" --arg replacement "$scratch/blocks.json" \
  '{Replace: {($source): $replacement}}' > "$scratch/overlay.json"
go -C "$root/packages/envoy" build -tags testhooks -overlay "$scratch/overlay.json" \
  -o "$scratch/dispatch" ./cmd/dispatch || fail "build the control Dispatch at schema $version"
note "built the control Dispatch at schema $version; plan_task.pull_request first writable at $writer"
pass

export LEGION_E2E_PR_TASK_CONTROL_DISPATCH="$scratch/dispatch"
export LEGION_E2E_PR_TASK_WRITER_VERSION="$writer"
(live_daemon_proof 'plan task pull request' plan-task-pull-request TestPlanTaskPullRequestLive \
  "${PLAN_TASK_PULL_REQUEST_EVIDENCE_DIR:-}")
