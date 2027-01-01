#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
module=$1
import_prefix=$2
binaries=$root/$3
test2json=$root/$4
shift 4
matrix=
subtests=
may_skip=${FORCED_ORDER_MAY_SKIP:-}
if [[ -n ${FORCED_ORDER_CASE+set} ]]; then
  [[ $FORCED_ORDER_CASE =~ ^Test[A-Za-z0-9_]*(/[A-Za-z0-9_-]+)*$ ]] || {
    echo "forced-order-run.sh: FORCED_ORDER_CASE '$FORCED_ORDER_CASE' is no <test> or <test>/<subtest path>: give Test followed by letters, digits or underscores, then any /<subtest> of letters, digits, underscores or hyphens" >&2
    exit 2
  }
  matrix=${FORCED_ORDER_CASE%%/*}
  [[ $FORCED_ORDER_CASE != */* ]] || subtests=${FORCED_ORDER_CASE#*/}
  may_skip=
fi
count=${FORCED_ORDER_COUNT-1}
[[ $count =~ ^[1-9][0-9]{0,6}$ ]] && (( count <= 1000000 )) ||
  { echo "forced-order-run.sh: FORCED_ORDER_COUNT '$count' is no whole number from 1 to 1000000" >&2; exit 2; }
[[ $count == 1 || -n $matrix ]] || { echo "forced-order-run.sh: FORCED_ORDER_COUNT $count repeats only the case FORCED_ORDER_CASE names, and it names none" >&2; exit 2; }
[ "$#" -gt 0 ] || { echo "forced-order-run.sh: no packages to run" >&2; exit 2; }
events_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
mkdir -p "$events_dir"
events_dir=$(mktemp -d "$events_dir/go-test-events.XXXXXX")

shards=${TEST_TOTAL_SHARDS:-1}
shard=${TEST_SHARD_INDEX:-0}
if [[ ! $shards =~ ^[1-9][0-9]*$ || ! $shard =~ ^(0|[1-9][0-9]*)$ ]] || (( shard >= shards )); then
  echo "forced-order-run.sh: invalid Bazel shard $shard of $shards" >&2
  exit 2
fi
if (( shards > 1 )); then
  touch "${TEST_SHARD_STATUS_FILE:?Bazel sets TEST_SHARD_STATUS_FILE}"
fi

list_tests() (
  cd "$root/$module/$1" || exit
  "$2" -test.list '^TestForcedOrder' | awk '/^TestForcedOrder[[:alnum:]_]*$/'
)

run_case() {
  local path=$1 binary=$2 name=$3 subtests=${4:-} count=${5:-1} events status=0 statuses=() pattern part parts=()
  pattern="^${name}\$"
  if [[ -n $subtests ]]; then
    IFS=/ read -r -a parts <<<"$subtests"
    for part in "${parts[@]}"; do pattern+="/^${part}\$"; done
  fi
  events=$(mktemp "$events_dir/$name.XXXXXX.jsonl")
  (
    cd "$root/$module/$path" || exit
    "$test2json" -t -p "$import_prefix/$path" "$binary" \
      -test.paniconexit0 -test.v=test2json -test.count="$count" \
      -test.timeout "${GO_TEST_TIMEOUT:-10m}" -test.run "$pattern"
  ) | tee --output-error=exit "$events" | jq --unbuffered -j '.Output // empty' || {
    statuses=("${PIPESTATUS[@]}")
    for status in "${statuses[@]}"; do
      (( status == 0 )) || break
    done
  }
  if (( status != 0 )); then
    echo "FAIL $import_prefix/$path (test process exited $status)" >&2
    return "$status"
  fi
  if ! jq -es --arg name "$name" --arg subtests "$subtests" --argjson count "$count" --arg may_skip " $may_skip " '
    ([.[] | select(.Test == $name and
      (.Action == "pass" or (.Action == "skip" and ($may_skip | contains(" " + $name + " ")))))] | length >= $count) and
    ($subtests == "" or ([.[] | select(.Action == "pass" and .Test == $name + "/" + $subtests)] | length >= $count))
  ' "$events" >/dev/null; then
    echo "FAIL $import_prefix/$path ($name did not pass $count time(s)${subtests:+, each with a pass of $name/$subtests})" >&2
    return 1
  fi
  echo "ok $import_prefix/$path"
}

pids=()
seen=0 ran=0 failed=0
for package; do
  path=${package#./}
  binary=$binaries/${path##*/}.test
  listing=$(list_tests "$path" "$binary")
  if [[ -z $listing ]]; then
    echo "FAIL $import_prefix/$path (no TestForcedOrder test listed)" >&2
    exit 1
  fi
  while IFS= read -r name; do
    if [[ -n $matrix ]]; then
      [[ $name == "$matrix" ]] || continue
      run_case "$path" "$binary" "$name" "$subtests" "$count" || failed=1
    else
      index=$seen
      seen=$((seen + 1))
      (( index % shards == shard )) || continue
      run_case "$path" "$binary" "$name" &
      pids+=("$!")
    fi
    ran=$((ran + 1))
  done <<<"$listing"
done
for index in "${!pids[@]}"; do
  wait "${pids[$index]}" || failed=1
done
if (( ran == 0 )); then
  if [[ -n $matrix ]]; then
    echo "FAIL $import_prefix (FORCED_ORDER_CASE names $matrix, which no package of the run lists as a TestForcedOrder test)" >&2
  else
    echo "FAIL $import_prefix (shard $shard of $shards did not schedule its cases)" >&2
  fi
  exit 1
fi
"$root/packages/envoy/scripts/go-test-report.sh" "$failed" "$events_dir"/*.jsonl || failed=1
exit "$failed"
