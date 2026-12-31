#!/usr/bin/env bash
# labels.sh <head> <tree> <base>: c-import with its three planted imports, and the two rows on nats-server 2.10.29.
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
git apply /work/tmp/s4.patch || { echo "tester: s4 DOES NOT APPLY"; exit 66; }
run_label legacycap-s4 3 //packages/envoy/internal/bus/legacycap:legacycap_test
tr -d '\026' < "$proof/legacycap-s4.log" | grep -hE '_test\.go:[0-9]+: |knows no fast batch|--- FAIL' | cut -c1-300 | sort -u | head -8 | sed 's/^/tester:   /'
git apply -R /work/tmp/s4.patch
run_label legacycap-again 0 //packages/envoy/internal/bus/legacycap:legacycap_test
git status --porcelain | tee "$proof/status-after"
[[ ! -s "$proof/status-after" ]] || bad=1
"${bazel[@]}" shutdown
echo "LABELS DONE bad=$bad"
exit "$bad"
