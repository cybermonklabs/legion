#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 2 || $# -gt 3 || ! $1 =~ ^[a-zA-Z0-9][a-zA-Z0-9_-]*$ ]]; then
  printf 'usage: LEGION_TEST_PG_DSN=<isolated local PostgreSQL DSN> %s SUBJECT EVIDENCE_DIR [CHECKOUT]\n' "$0" >&2
  printf 'Set LEGION_E2E_OPERATOR_MERGE_FORM=named for a checkout that supports merge_of.\n' >&2
  exit 2
fi

subject=$1
source_root=$(cd "$(dirname "$0")/../.." && pwd -P)
root=$(cd "${3:-$source_root}" && pwd -P)
mkdir -p "$2/$subject"
evidence=$(cd "$2" && pwd -P)
revision=$(git -C "$root" rev-parse HEAD)
run_dir=$(mktemp -d "$evidence/$subject/run.XXXXXX")

# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$source_root/scripts/e2e/lib/loopback-dsn.sh"
db_host=
require_loopback_env db_host LEGION_TEST_PG_DSN 'the operator scenario creates and drops scratch databases' || {
  printf '%s\n' "$db_host" >&2
  exit 2
}

if [[ ! -d "$root/node_modules" ]]; then
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts)
fi

stamp_output=$(bash "$root/packages/envoy/scripts/nats-server-stamp.sh")
mapfile -t stamp <<<"$stamp_output"

overlay=()
if [[ "$source_root" != "$root" ]]; then
  overlay_path="$run_dir/test-overlay.json"
  python3 - "$source_root" "$root" "$overlay_path" <<'PY'
import json
import sys
from pathlib import Path

source, target, output = map(Path, sys.argv[1:])
tests = Path('packages/daemon/internal/daemon')
names = (
    'composed_outside_slot_test.go',
    'composed_workflows_delivery_live_test.go',
    'composed_workflows_operator_report_order_live_test.go',
    'composed_workflows_operator_scenario_live_test.go',
    'composed_workflows_worker_live_test.go',
)
output.write_text(json.dumps({'Replace': {str(target / tests / name): str(source / tests / name) for name in names}}))
PY
  overlay=(-overlay "$overlay_path")
fi

status=0
env -u LEGION_TEST_NATS_URLS -u LEGION_TEST_NATS_MONITOR_URLS \
  -u LEGION_E2E_PREBUILT_ENVOY -u LEGION_TEST_BUILD_BAZEL -u DISPATCH_TEST_BAZEL_TEMPLATE -u CHECK_STATES_LISTENER_BIN \
  LEGION_E2E_REPO_ROOT="$root" \
  LEGION_E2E_OPERATOR_SUBJECT="$subject" \
  LEGION_E2E_OPERATOR_REVISION="$revision" \
  LEGION_E2E_OPERATOR_TIMELINES="$run_dir" \
  LEGION_E2E_COMPOSED_EVIDENCE="$run_dir" \
  DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  GOFLAGS="${GOFLAGS:-} -p=4" \
  GOMAXPROCS=4 \
  go -C "$root/packages/daemon" test "${overlay[@]}" -tags e2e "${stamp[@]}" -count=1 -timeout=15m -v \
    -run '^TestComposedOperatorScenarioLive$' ./internal/daemon 2>&1 | tee "$run_dir/test.log" || status=$?

for order in c1-needs-a c2-needs-a signed-event-first report-first; do
  name="$subject-$order.md"
  if [[ ! -s "$run_dir/$name" ]]; then
    printf '# %s · %s · NOT RUN\n\nSubject revision %s.\n\nThe live test did not emit a timeline. [Runner log](%s).\n' \
      "$subject" "$order" "$revision" "$run_dir/test.log" >"$run_dir/$name"
    if [[ "$status" == 0 ]]; then
      status=1
    fi
  fi
  cp "$run_dir/$name" "$evidence/$name"
done
printf 'Operator scenario evidence: %s\n' "$run_dir"
exit "$status"
