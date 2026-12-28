#!/usr/bin/env bash
# labels43.sh <head> <tree> <base>: c-import with three controls, both 2.10 rows, the compose tests, and S3 on the real 2.10.29 server.
set -Eeuo pipefail
head=${1:?} tree=${2:?} base=${3:?}
proof=/work/tester-proof work=${TMPDIR:-/work/tmp}/tester
mkdir -p "$proof/bin" "$work"
cd "${RT_ROOT:?}"
[[ $(git rev-parse HEAD) == "$head" && $(git rev-parse 'HEAD^{tree}') == "$tree" ]] || { echo 'checkout is not the pinned head' >&2; exit 65; }
git diff --exit-code HEAD --
printf '%s\n' "$head" "$tree" "$base" > "$proof/source"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$proof/bin/bazel"
chmod +x "$proof/bin/bazel"
export LEGION_BASE_SHA=$base LEGION_BASE_SNAPSHOTS=$work/base-snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$LEGION_BASE_SHA" "$LEGION_BASE_SNAPSHOTS"
bazel=("$proof/bin/bazel" --output_user_root="$work/bazel" --host_jvm_args=-Xmx2048m)
flags=(--config=ci --nocache_test_results --jobs=8 --local_test_jobs=1 --local_resources=memory=14000
  "--repo_env=LEGION_BASE_SHA=$LEGION_BASE_SHA" "--repo_env=LEGION_BASE_SNAPSHOTS=$LEGION_BASE_SNAPSHOTS"
  --test_output=all --nobuild_event_json_file_path_conversion)
logs=$("${bazel[@]}" info --config=ci bazel-testlogs 2> "$proof/bazel-info.log")

run_label() { # name wanted-exit label [extra bazel args...]
  local name=$1 want=$2 label=$3; shift 3
  local exit=0
  "${bazel[@]}" test "${flags[@]}" "$@" --build_event_json_file="$proof/$name-bep.json" "$label" > "$proof/$name.log" 2>&1 || exit=$?
  printf '%s\n' "$exit" > "$proof/$name-exit"
  local rel=${label#//}; rel=${rel/:/\/}
  mkdir -p "$proof/$name"
  cp -L "$logs/$rel/"test.{log,xml} "$proof/$name/" 2>/dev/null || true
  printf 'tester: %s exit=%s want=%s\n' "$name" "$exit" "$want"
  grep -hE '^=== RUN|--- (PASS|FAIL|SKIP)|database_skips|(PASSED|FAILED|TIMEOUT|NO STATUS) ' "$proof/$name.log" | tr -d '\026' | tail -n 30 || true
  [[ $exit == "$want" ]] || bad=1
}

bad=0
run_label aws-natslive 0 //packages/envoy/infra/aws:aws_natslive_test
run_label core-callout 0 //packages/envoy/infra/core:core_natslive_test '--test_filter=^(TestACalloutAnswerInsideTheRenderedTimeoutAdmitsTheClient|TestCalloutTimeoutReloadKeepsExistingConnection|TestCalloutTimeoutWithTLSKeepsTwoSeconds)$'
run_label gcp-closed 0 //packages/envoy/infra/gcp:gcp_natslive_test '--test_filter=^TestClusteredHubChartPassesTheClosedLimitCheck$'
run_label gcp-automation 0 //packages/envoy/infra/gcp:gcp_gcpautomation_test

git status --porcelain | tee "$proof/status-after"
[[ ! -s "$proof/status-after" ]] || bad=1
"${bazel[@]}" shutdown
echo "LABELS DONE bad=$bad"
exit "$bad"
