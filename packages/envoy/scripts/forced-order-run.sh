#!/usr/bin/env bash
set -euo pipefail

root=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
deadline_end=${LEGION_DEADLINE_END:-}
if [[ ! $deadline_end =~ ^[1-9][0-9]*$ ]]; then
  echo "forced-order-run.sh: LEGION_DEADLINE_END='$deadline_end' is not the epoch second bazel/sh/deadline.sh sets as the end of its budget" >&2
  exit 2
fi
(
  hz=$(getconf CLK_TCK) btime=$(awk '/^btime/ { print $2 }' /proc/stat) pid=$$
  while [ "$pid" -gt 1 ] && read -r stat <"/proc/$pid/stat"; do
    rest=${stat##*) }
    # shellcheck disable=SC2086
    set -- $rest
    printf 'measure-d: pid=%s start=%s cmd=%s\n' "$pid" "$(awk -v s="${20}" -v h="$hz" -v b="$btime" 'BEGIN { printf "%.2f", b + s / h }')" "$(tr '\0' ' ' <"/proc/$pid/cmdline" | cut -c1-160)"
    pid=$2
  done
  printf 'measure-d: runner now=%s LEGION_DEADLINE_END=%s\n' "$(date +%s.%N)" "$deadline_end"
) >&2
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
# cuts shows what the running cases wrote up to the cut. A case still running quit_lead_ms past the
# end of deadline.sh's budget, 1 to 2 s before its TERM, gets SIGQUIT, on which Go prints every
# goroutine's stack. That is as late as leaves the dump, a quarter of a second at most under load,
# about four times its length before the TERM; Bazel's own TERM comes as much earlier as deadline.sh
# took to start. quit_launcher, test2json's child, reads the clock to the microsecond just before it
# execs timeout, since whole seconds, or the start-up of test2json under load, would move the quit
# up to a second later. A case that starts past the moment gets 0.2 s, time for Go to take the
# signal. timeout's notice of the signal becomes the runner's line that names the case. The binary
# keeps go test's alarm at GO_TEST_TIMEOUT and never sees LEGION_DEADLINE_END: testwait counts each
# wait's bound back from that alarm, so an alarm at the budget would end these cases' waits early.
quit_lead_ms=4000
# shellcheck disable=SC2016 # the launcher's bash expands these
quit_launcher='left=$(($1 - ${EPOCHREALTIME//[!0-9]/}))
((left > 200000)) || left=200000
printf -v left "%d.%06ds" $((left / 1000000)) $((left % 1000000))
shift
exec timeout --foreground --verbose --signal=QUIT "$left" "$@"'
run_case() {
  local path=$1 binary=$2 name=$3 prefix=$4 events status statuses=(0 0 0)
  events=$(mktemp "$events_dir/$name.XXXXXX.jsonl")
  (
    cd "$root/$module/$path" || exit
    exec env -u LEGION_DEADLINE_END "$test2json" -t -p "$import_prefix/$path" \
      bash -c "$quit_launcher" forced-order-quit "$((deadline_end * 1000000 + quit_lead_ms * 1000))" "$binary" \
      -test.paniconexit0 -test.v=test2json -test.count=1 \
      -test.timeout "${GO_TEST_TIMEOUT:-10m}" -test.run "^${name}$"
  ) | tee "$events" | jq --unbuffered -j --arg prefix "$prefix" --arg name "$name" --argjson lead_ms "$quit_lead_ms" --arg end "$deadline_end" '
    def clock: (floor | strftime("%H:%M:%S.")) + ((. * 1000 | floor) % 1000 + 1000 | tostring | .[1:]) + "Z";
    .Output // empty
    | if startswith("timeout: sending signal QUIT") then
        "forced-order-run.sh: \($name) still runs at \(now | clock), \($lead_ms / 1000) s past the end of the deadline budget (\($end | tonumber | strftime("%H:%M:%SZ"))) and before its TERM: it is sent SIGQUIT, so Go prints the stack of every goroutine\n"
      else . end
    | $prefix + .
  ' || statuses=("${PIPESTATUS[@]}")
  status=${statuses[0]}
  if (( statuses[1] != 0 || statuses[2] != 0 )); then
    echo "${prefix}FAIL $import_prefix/$path ($name's events did not all reach the log: tee exited ${statuses[1]}, jq ${statuses[2]})" >&2
    return 1
  fi
  if (( status != 0 )); then
    if jq -es 'any(.[]; (.Output // "") | startswith("timeout: sending signal QUIT"))' "$events" >/dev/null; then
      echo "${prefix}FAIL $import_prefix/$path ($name was sent SIGQUIT past the end of the deadline budget; its stacks above ended by $(date -u +%H:%M:%S.%3NZ))" >&2
    else
      echo "${prefix}FAIL $import_prefix/$path (test process exited $status)" >&2
    fi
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
