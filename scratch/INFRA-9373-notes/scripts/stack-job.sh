#!/usr/bin/env bash
# stack-job.sh: applies the staged stack-fix.patch, builds the release-1 stack lanes the staged
# lanes.txt names, then runs them one at a time, under /work/out/stack, keeping each lane's log.
set -uo pipefail
: "${RT_INPUTS:?}"
git update-index -q --refresh || true
if [[ -s $RT_INPUTS/stack-fix.patch ]]; then git apply "$RT_INPUTS/stack-fix.patch" || exit 2; fi
source "$RT_INPUTS/bazel-shell-setup.sh"
set +e
out=/work/out/stack
mkdir -p "$out"
mapfile -t lanes < <(grep -v -E '^\s*(#|$)' "$RT_INPUTS/lanes.txt")
targets=("${lanes[@]/#/\/\/packages\/envoy-client:bun_test_release_one_stack_}")
bazel build --config=ci "${targets[@]}" >"$out/build.log" 2>&1
echo "build exit=$?" | tee "$out/build-status.txt"
bazel test --config=ci --nocache_test_results --local_test_jobs=1 --test_output=all \
  --test_env=LEGION_BASE_SHA="$LEGION_BASE_SHA" --build_event_json_file="$out/bep.json" \
  "${targets[@]}" >"$out/bazel.log" 2>&1
status=$?
echo "stack exit=$status" | tee "$out/status.txt"
python3 - "$out/bep.json" <<'PY' | tee "$out/attempts.tsv"
import json, sys
print("label\tstatus\tattempt_ms")
for line in open(sys.argv[1]):
    try:
        event = json.loads(line)
    except ValueError:
        continue
    test = event.get("id", {}).get("testResult")
    if test:
        result = event.get("testResult", {})
        print("\t".join((test["label"], result.get("status", ""), str(result.get("testAttemptDurationMillis", "")))))
PY
testlogs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
for lane in "${lanes[@]}"; do
  log=$testlogs/packages/envoy-client/bun_test_release_one_stack_$lane/test.log
  [[ -f $log ]] && cp "$log" "$out/$lane.test.log"
done
bazel shutdown
exit "$status"
