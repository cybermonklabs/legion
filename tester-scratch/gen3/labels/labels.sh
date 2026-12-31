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
orbit=//packages/envoy/internal/orbitimports:orbitimports_test
run_label import-head 0 $orbit
run_label legacycap-head 0 //packages/envoy/internal/bus/legacycap:legacycap_test
run_label outbox-natslive-head 0 //packages/envoy/internal/dispatch/outbox:outbox_natslive_test
run_label containment-head 0 //packages/envoy/infra/core:layoutlive_test
run_label aws-health-head 0 //packages/envoy/infra/aws:aws_test
tr -d '\026' < "$proof/containment-head.log" | cat - <(tr -d '\026' < "$proof/aws-health-head.log") | grep -hE -- '--- (PASS|FAIL|SKIP): (TestNoPush|TestTheContainment|TestDispatchConstructTakes|TestDispatchHoldsBack)' | grep -v / | sort -u | sed 's/^/tester:   /'
plant() { # name directory package
  mkdir -p "$2"; printf 'package %s\n\nimport _ "github.com/synadia-io/orbit.go/jetstreamext"\n' "$3" > "$2/zz_tester_import_control.go"; git add -N "$2/zz_tester_import_control.go"
  run_label "$1" 3 $orbit
  grep -hoE '[^ ]*zz_tester_import_control.go imports .*' "$proof/$1.log" | sort -u | head -2 | sed "s/^/tester:   $1 names /" | grep . || { echo "tester: $1 NAMES NO FILE"; bad=1; }
  git rm -q --cached "$2/zz_tester_import_control.go"; rm -f "$2/zz_tester_import_control.go"; rmdir "$2" 2>/dev/null || true
}
plant import-outbox packages/envoy/internal/dispatch/outbox outbox
plant import-no-build packages/envoy/internal/dispatch/zztester zztester
plant import-under-bus packages/envoy/internal/bus/zzsub zzsub

git status --porcelain | tee "$proof/status-after"
[[ ! -s "$proof/status-after" ]] || bad=1
"${bazel[@]}" shutdown
echo "LABELS DONE bad=$bad"
exit "$bad"
