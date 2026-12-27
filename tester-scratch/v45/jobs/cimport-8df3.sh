#!/usr/bin/env bash
# c-import at 8df3c00b: CI-configured label at head, then three forbidden imports (outbox, no-BUILD dir, bus subpackage).
set -Eeuo pipefail
head=${1:?} tree=${2:?} base=${3:?}
label=//packages/envoy/internal/textcheck:textcheck_orbit_imports_test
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

run() { # name wanted-exit
  local exit=0
  "${bazel[@]}" test "${flags[@]}" --build_event_json_file="$proof/$1-bep.json" "$label" > "$proof/$1.log" 2>&1 || exit=$?
  printf '%s\n' "$exit" > "$proof/$1-exit"
  mkdir -p "$proof/$1"
  cp -L "$logs/packages/envoy/internal/textcheck/textcheck_orbit_imports_test/"test.{log,xml} "$proof/$1/" || true
  printf 'tester: %s exit=%s want=%s\n' "$1" "$exit" "$2"
  grep -hE '^=== RUN|--- (PASS|FAIL)|imports "|(PASSED|FAILED|TIMEOUT|NO STATUS) ' "$proof/$1.log" | tr -d '\026' | sort -u || true
  [[ $exit == "$2" ]] || bad=1
}
bad=0
import=$'import _ "github.com/synadia-io/orbit.go/jetstreamext"\n'
run head 0

one=packages/envoy/internal/dispatch/outbox/zz_tester_import_control.go
printf 'package outbox\n\n%s' "$import" > "$one"
run control-outbox 3
rm "$one"

mkdir -p packages/envoy/internal/dispatch/zz-tester
two=packages/envoy/internal/dispatch/zz-tester/zz_tester_import_control.go
printf 'package zztester\n\n%s' "$import" > "$two"
run control-no-build-file 3
rm "$two"
rmdir packages/envoy/internal/dispatch/zz-tester

mkdir -p packages/envoy/internal/bus/zzsub
three=packages/envoy/internal/bus/zzsub/zz_tester_import_control.go
printf 'package zzsub\n\n%s' "$import" > "$three"
run control-bus-subpkg 3
rm "$three"
rmdir packages/envoy/internal/bus/zzsub

git status --porcelain | tee "$proof/status-after"
[[ ! -s "$proof/status-after" ]] || bad=1
"${bazel[@]}" shutdown
exit "$bad"
