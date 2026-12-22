#!/usr/bin/env bash
# Run the prebuilt hooked race tests from each package's own directory, as go test does.
set -euo pipefail

root=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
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

run_case() {
  local path=$1 binary=$2 name=$3 events status=0
  events=$(mktemp "$events_dir/$name.XXXXXX.jsonl")
  (
    cd "$root/$module/$path" || exit
    "$test2json" -t -p "$import_prefix/$path" "$binary" \
      -test.paniconexit0 -test.v=test2json -test.count=1 \
      -test.timeout "${GO_TEST_TIMEOUT:-10m}" -test.run "^${name}$"
  ) >"$events" || status=$?
  jq -j '.Output // empty' "$events"
  if (( status != 0 )); then
    echo "FAIL $import_prefix/$path (test process exited $status)" >&2
    return "$status"
  fi
  # This compatibility case already skips when the linked server has no applicable hold.
  if ! jq -es --arg name "$name" '
    any(.[]; .Test == $name and
      (.Action == "pass" or
       (.Action == "skip" and $name == "TestForcedOrderACreateByStartSequenceWaitsForEveryCopyOfTheStream")))
  ' "$events" >/dev/null; then
    echo "FAIL $import_prefix/$path ($name did not pass)" >&2
    return 1
  fi
  echo "ok $import_prefix/$path"
}

# Each case needs its own process: the hooked broker allows one active hook per process.
# In the linked suite every test name belongs to exactly one shard. The intake suite instead
# spreads the collision matrix over every shard and runs the other cases on shard zero.
pids=() logs=()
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
      run_case "$path" "$binary" "$name" || failed=1
    else
      index=$seen
      seen=$((seen + 1))
      (( index % shards == shard )) || continue
      log=$(mktemp "$TEST_TMPDIR/$name.XXXXXX.log")
      run_case "$path" "$binary" "$name" >"$log" 2>&1 &
      pids+=("$!")
      logs+=("$log")
    fi
    ran=$((ran + 1))
  done <<<"$listing"
done
for index in "${!pids[@]}"; do
  wait "${pids[$index]}" || failed=1
  cat -- "${logs[$index]}"
done
if (( ran == 0 )) || [[ -n $matrix && $matrix_found == 0 ]]; then
  echo "FAIL $import_prefix (shard $shard of $shards did not schedule its cases)" >&2
  exit 1
fi
exit "$failed"
