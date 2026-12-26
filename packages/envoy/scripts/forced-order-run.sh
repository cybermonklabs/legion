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

log_line() {
  local prefix=$1 line=$2 fallback=$3 status=0
  "$output" -lock "$log_lock" -prefix "$prefix" -line "$line" || status=$?
  if (( status != 0 )); then
    printf '%s (forced-order-output exited %s while writing a log line)\n' "$fallback" "$status" >&2
    return 1
  fi
}

list_tests() (
  local path=$1 binary=$2 verdict pipeline=(0 0)
  cd "$root/$module/$path" || exit
  {
    env -u LEGION_DEADLINE_END LEGION_STACKS_AT="$deadline_end" \
      "$binary" -test.list '^TestForcedOrder' 2>&1 1>&3 |
      while IFS= read -r line || [[ -n $line ]]; do
        "$output" -lock "$log_lock" -prefix "$import_prefix/$path discovery: " -line "$line" || exit "$?"
      done || pipeline=("${PIPESTATUS[@]}")
  } 3>&1 1>&2
  if (( pipeline[0] != 0 )); then
    verdict="FAIL $import_prefix/$path (discovery exited ${pipeline[0]})"
    log_line "" "$verdict" "$import_prefix/$path discovery: $verdict" >&2 || true
  fi
  if (( pipeline[1] != 0 )); then
    verdict="FAIL $import_prefix/$path (forced-order-output exited ${pipeline[1]} while writing discovery diagnostics)"
    log_line "$import_prefix/$path discovery: " "$verdict" "$import_prefix/$path discovery: $verdict" >&2 || true
  fi
  (( pipeline[0] == 0 && pipeline[1] == 0 ))
)

run_case() {
  local path=$1 binary=$2 name=$3 prefix=$4 events verdict fallback failures= status=1 pipeline=(0 0 0)
  events=$(mktemp "$events_dir/$name.XXXXXX.jsonl")
  (
    cd "$root/$module/$path" || exit
    exec env -u LEGION_DEADLINE_END LEGION_STACKS_AT="$deadline_end" \
      "$test2json" -t -p "$import_prefix/$path" "$binary" \
      -test.paniconexit0 -test.v=test2json -test.count=1 \
      -test.timeout "${GO_TEST_TIMEOUT:-10m}" -test.run "^${name}$"
  ) | tee "$events" | "$output" -lock "$log_lock" -prefix "$prefix" || pipeline=("${PIPESTATUS[@]}")
  if (( pipeline[2] != 0 )); then
    failures="$name's output did not all reach the log: forced-order-output exited ${pipeline[2]}"
  fi
  if (( pipeline[1] != 0 )); then
    failures+="${failures:+; }$name's events did not all reach the log: tee exited ${pipeline[1]}"
  fi
  if (( pipeline[0] != 0 )); then
    failures+="${failures:+; }test process exited ${pipeline[0]}"
  fi
  if [[ -n $failures ]]; then
    verdict="FAIL $import_prefix/$path ($failures)"
  elif ! jq -es --arg name "$name" --arg may_skip " ${FORCED_ORDER_MAY_SKIP:-} " '
    any(.[]; .Test == $name and
      (.Action == "pass" or (.Action == "skip" and ($may_skip | contains(" " + $name + " ")))))
  ' "$events" >/dev/null; then
    verdict="FAIL $import_prefix/$path ($name did not pass)"
  else
    status=0
    verdict="ok $import_prefix/$path"
  fi
  if (( status == 0 )); then
    fallback="$name: FAIL $import_prefix/$path"
  else
    fallback="$name: $verdict"
  fi
  log_line "$prefix" "$verdict" "$fallback" || return 1
  return "$status"
}

pids=()
seen=0 ran=0 failed=0 matrix_found=0
for package; do
  path=${package#./}
  binary=$binaries/${path##*/}.test
  if ! listing=$(list_tests "$path" "$binary" | awk '/^TestForcedOrder[[:alnum:]_]*$/'); then
    failed=1
    break
  fi
  if [[ -z $listing ]]; then
    verdict="FAIL $import_prefix/$path (no TestForcedOrder test listed)"
    log_line "" "$verdict" "$verdict" >&2 || true
    failed=1
    break
  fi
  while IFS= read -r name; do
    if [[ -n $matrix ]]; then
      if [[ $name == "$matrix" ]]; then
        matrix_found=1
      elif (( shard != 0 )) || [[ -n ${FORCED_ORDER_INTAKE_R3_TREATMENT:-} ]]; then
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
  verdict="FAIL $import_prefix (shard $shard of $shards did not schedule its cases)"
  log_line "" "$verdict" "$verdict" >&2 || true
  exit 1
fi
exit "$failed"
