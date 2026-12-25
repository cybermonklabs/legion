#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
deadline_end=${LEGION_DEADLINE_END:-}
if [[ ! $deadline_end =~ ^[1-9][0-9]*$ ]]; then
  echo "forced-order-run.sh: LEGION_DEADLINE_END='$deadline_end' is not the epoch second bazel/sh/deadline.sh sets as the end of its budget" >&2
  exit 2
fi
module=$1
import_prefix=$2
binaries=$root/$3
test2json=$root/$4
output=$root/$5
matrix=$6
[[ $matrix != - ]] || matrix=
shift 6
[ "$#" -gt 0 ] || { echo "forced-order-run.sh: no packages to run" >&2; exit 2; }
events_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
mkdir -p "$events_dir"

shards=${TEST_TOTAL_SHARDS:-1}
shard=${TEST_SHARD_INDEX:-0}
if [[ ! $shards =~ ^[1-9][0-9]*$ || ! $shard =~ ^(0|[1-9][0-9]*)$ ]] || (( shard >= shards )); then
  echo "forced-order-run.sh: invalid Bazel shard $shard of $shards" >&2
  exit 2
fi
if (( shards > 1 )); then
  touch "${TEST_SHARD_STATUS_FILE:?Bazel sets TEST_SHARD_STATUS_FILE}"
fi
log_lock=$(mktemp "$TEST_TMPDIR/forced-order-log.XXXXXX.lock")

list_tests() (
  cd "$root/$module/$1" || exit
  env -u LEGION_DEADLINE_END LEGION_STACKS_AT="$deadline_end" \
    "$2" -test.list '^TestForcedOrder' | awk '/^TestForcedOrder[[:alnum:]_]*$/'
)

run_case() {
  local path=$1 binary=$2 name=$3 prefix=$4 events status_file status=1 pipeline=(0 0)
  events=$(mktemp "$events_dir/$name.XXXXXX.jsonl")
  status_file=$(mktemp "$TEST_TMPDIR/$name.XXXXXX.status")
  (
    local test_status=(0 0) verdict
    (
      cd "$root/$module/$path" || exit
      exec env -u LEGION_DEADLINE_END LEGION_STACKS_AT="$deadline_end" \
        "$test2json" -t -p "$import_prefix/$path" "$binary" \
        -test.paniconexit0 -test.v=test2json -test.count=1 \
        -test.timeout "${GO_TEST_TIMEOUT:-10m}" -test.run "^${name}$"
    ) | tee "$events" || test_status=("${PIPESTATUS[@]}")
    if (( test_status[1] != 0 )); then
      verdict="FAIL $import_prefix/$path ($name's events did not all reach the log: tee exited ${test_status[1]})"
    elif (( test_status[0] != 0 )); then
      status=${test_status[0]}
      verdict="FAIL $import_prefix/$path (test process exited $status)"
    elif ! jq -es --arg name "$name" --arg may_skip " ${FORCED_ORDER_MAY_SKIP:-} " '
      any(.[]; .Test == $name and
        (.Action == "pass" or (.Action == "skip" and ($may_skip | contains(" " + $name + " ")))))
    ' "$events" >/dev/null; then
      verdict="FAIL $import_prefix/$path ($name did not pass)"
    else
      status=0
      verdict="ok $import_prefix/$path"
    fi
    printf '%s\n' "$status" >"$status_file"
    jq -nc --arg verdict "$verdict" '{ForcedOrderVerdict: $verdict}'
  ) | "$output" -lock "$log_lock" -prefix "$prefix" || pipeline=("${PIPESTATUS[@]}")
  read -r status <"$status_file" || status=1
  rm -f -- "$status_file"
  if (( pipeline[0] != 0 && pipeline[1] == 0 )); then
    "$output" -lock "$log_lock" -prefix "$prefix" \
      -line "FAIL $import_prefix/$path ($name's verdict could not be encoded by jq)" || return 1
  fi
  (( pipeline[0] == 0 && pipeline[1] == 0 )) || return 1
  return "$status"
}

pids=()
seen=0 ran=0 failed=0 matrix_found=0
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
      if [[ $name == "$matrix" ]]; then
        matrix_found=1
      elif (( shard != 0 )); then
        continue
      fi
      run_case "$path" "$binary" "$name" "" || failed=1
    else
      index=$seen
      seen=$((seen + 1))
      (( index % shards == shard )) || continue
      run_case "$path" "$binary" "$name" "$name: " &
      pids+=("$!")
    fi
    ran=$((ran + 1))
  done <<<"$listing"
done
for pid in "${pids[@]}"; do
  wait "$pid" || failed=1
done
if (( ran == 0 )) || [[ -n $matrix && $matrix_found == 0 ]]; then
  echo "FAIL $import_prefix (shard $shard of $shards did not schedule its cases)" >&2
  exit 1
fi
exit "$failed"
