#!/usr/bin/env bash
# rows-job.sh <labels-file> [guard]: applies the staged rows.patch (and guardpin.patch with
# "guard"), builds every label, then runs them one at a time with every test log kept, under
# /work/out/labels. A staged filter.txt that is not empty names the tests to run (--test_filter);
# a staged bazel-args.txt adds one bazel test flag per line.
set -uo pipefail
: "${RT_INPUTS:?}"
labels=$RT_INPUTS/${1:?Name the staged labels file}
git update-index -q --refresh || true
shopt -s nullglob
applied=0
for patch in "$RT_INPUTS"/*rows.patch; do
  [[ -s $patch ]] || continue
  git apply "$patch" || { echo "patch $(basename "$patch") does not apply" >&2; exit 2; }
  applied=$((applied + 1))
  echo "applied $(basename "$patch")"
done
echo "patches applied: $applied"
if [[ ${2:-} == guard ]]; then git apply "$RT_INPUTS/guardpin.patch" || exit 2; fi
source "$RT_INPUTS/bazel-shell-setup.sh"
out=/work/out/labels
mkdir -p "$out"
{ echo "patches applied: $applied"; git diff --stat; } >"$out/patches-applied.txt"
mapfile -t targets < <(grep -v -E '^\s*(#|$)' "$labels")
bazel build --config=ci "${targets[@]}" >"$out/build.log" 2>&1
echo "build exit=$?" | tee "$out/build-status.txt"
filter=()
if [[ -s $RT_INPUTS/filter.txt ]]; then filter=("--test_filter=$(tr -d '\n' <"$RT_INPUTS/filter.txt")"); fi
if [[ -s $RT_INPUTS/bazel-args.txt ]]; then mapfile -t extra < <(grep -v '^$' "$RT_INPUTS/bazel-args.txt"); filter+=("${extra[@]}"); fi
bazel test --config=ci --nocache_test_results --local_test_jobs=1 --test_output=all \
  --test_env=LEGION_BASE_SHA="$LEGION_BASE_SHA" --build_event_json_file="$out/bep.json" \
  "${filter[@]}" "${targets[@]}" >"$out/bazel.log" 2>&1
status=$?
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
bazel shutdown
exit "$status"
