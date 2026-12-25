#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
deadline_end=${LEGION_DEADLINE_END:?bazel/sh/deadline.sh sets LEGION_DEADLINE_END, the end of its budget}
module=$1
import_prefix=$2
binaries=$root/$3
test2json=$root/$4
matrix=$5
[[ $matrix != - ]] || matrix=
shift 5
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

list_tests() (
  cd "$root/$module/$1" || exit
  "$2" -test.list '^TestForcedOrder' | awk '/^TestForcedOrder[[:alnum:]_]*$/'
)

# Each case's events reach the log as test2json writes them, led by prefix, so a run the deadline
# cuts shows what the running cases wrote up to the cut. Its go test alarm is the whole seconds left
# of deadline.sh's budget at its start less one, as bazel/go/wrapper.sh gives a Go test's (at least
# 1 s, as 0 turns the alarm off): a case still running at the budget's end prints every goroutine's
# stack, under its own name, before deadline.sh's TERM.
run_case() {
  local path=$1 binary=$2 name=$3 prefix=$4 events left status=0
  events=$(mktemp "$events_dir/$name.XXXXXX.jsonl")
  left=$((deadline_end - $(date +%s) - 1))
  (
    cd "$root/$module/$path" || exit
    "$test2json" -t -p "$import_prefix/$path" "$binary" \
      -test.paniconexit0 -test.v=test2json -test.count=1 \
      -test.timeout "$((left > 0 ? left : 1))s" -test.run "^${name}$"
  ) | tee "$events" | jq --unbuffered -j --arg prefix "$prefix" '.Output // empty | $prefix + .' ||
    status=${PIPESTATUS[0]}
  if (( status != 0 )); then
    echo "${prefix}FAIL $import_prefix/$path (test process exited $status)" >&2
    return "$status"
  fi
  if ! jq -es --arg name "$name" --arg may_skip " ${FORCED_ORDER_MAY_SKIP:-} " '
    any(.[]; .Test == $name and
      (.Action == "pass" or (.Action == "skip" and ($may_skip | contains(" " + $name + " ")))))
  ' "$events" >/dev/null; then
    echo "${prefix}FAIL $import_prefix/$path ($name did not pass)" >&2
    return 1
  fi
  echo "${prefix}ok $import_prefix/$path"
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
