#!/usr/bin/env bash
# labels43.sh <head> <tree> <base>: c-import with three controls, both 2.10 rows, the compose tests, and S3 on the real 2.10.29 server.
set -Eeuo pipefail
head=${1:?} tree=${2:?} base=${3:?}
proof=/work/tester-proof work=${TMPDIR:-/work/tmp}/tester
mkdir -p "$proof/bin" "$work"
cd "${RT_ROOT:?}"
[[ $(git rev-parse HEAD) == "$head" && $(git rev-parse 'HEAD^{tree}') == "$tree" ]] || { echo 'checkout is not the pinned head' >&2; exit 65; }
git diff --exit-code HEAD --
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$base"
rm -rf "$work/base-snapshots"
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
run_label orbit-head 0 //packages/envoy/internal/orbitimports:orbitimports_test
run_label legacycap-head 0 //packages/envoy/internal/bus/legacycap:legacycap_test
run_label outbox-natslive-head 0 //packages/envoy/internal/dispatch/outbox:outbox_natslive_test
plant() { # name file package
  mkdir -p "$(dirname "$2")"
  printf 'package %s\n\nimport _ "github.com/synadia-io/orbit.go/jetstreamext"\n' "$3" > "$2"
  run_label "$1" 3 //packages/envoy/internal/orbitimports:orbitimports_test
  grep -F "$(basename "$(dirname "$2")")/zz_tester_import_control.go" "$proof/$1/test.log" "$proof/$1.log" | head -2 | cut -c1-300 || { echo "tester: $1 named no file"; bad=1; }
  rm "$2"; rmdir "$(dirname "$2")" 2>/dev/null || true
}
plant orbit-outbox packages/envoy/internal/dispatch/outbox/zz_tester_import_control.go outbox
plant orbit-nobuild packages/envoy/internal/dispatch/zz-tester/zz_tester_import_control.go zztester
plant orbit-under-bus packages/envoy/internal/bus/zzsub/zz_tester_import_control.go zzsub

git status --porcelain | tee "$proof/status-after"
[[ ! -s "$proof/status-after" ]] || bad=1
"${bazel[@]}" shutdown
echo "LABELS DONE bad=$bad"
exit "$bad"
