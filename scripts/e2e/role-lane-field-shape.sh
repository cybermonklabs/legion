#!/usr/bin/env bash
# c-field-shape schedules independent race-enabled test processes under continuing load.
# Run load only in a builds Job without a sandbox, never in an issue pod.
#   bash scripts/e2e/role-lane-field-shape.sh --runs 8 --load-per-cpu 8
#   bash scripts/e2e/role-lane-field-shape.sh --runs 8 --from-log FILE --status S
set -uo pipefail

test_name=TestRoleLaneForwardsOneRoleWithoutDelayingAnother
usage='usage: scripts/e2e/role-lane-field-shape.sh --runs N (--load-per-cpu L | --from-log FILE --status S)'
note() { printf 'role-lane-field-shape: %s\n' "$*"; }
usage_error() {
  printf 'role-lane-field-shape: %s\n%s\n' "$1" "$usage" >&2
  exit 2
}
runs='' load_per_cpu='' from_log='' status=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --runs | --load-per-cpu | --from-log | --status)
      [ "$#" -ge 2 ] || usage_error "$1 needs a value."
      case $1 in
        --runs) runs=$2 ;;
        --load-per-cpu) load_per_cpu=$2 ;;
        --from-log) from_log=$2 ;;
        --status) status=$2 ;;
      esac
      shift 2
      ;;
    *) usage_error "$1 is no option of this script." ;;
  esac
done
[[ $runs =~ ^[1-9][0-9]*$ ]] || usage_error '--runs takes a whole number of at least 1.'
for tool in awk jq; do
  command -v "$tool" >/dev/null || usage_error "$tool is required."
done
if [ -n "$from_log" ]; then
  [ -z "$load_per_cpu" ] || usage_error '--load-per-cpu and --from-log do not go together.'
  [[ $status =~ ^[0-9]+$ ]] || usage_error '--from-log needs --status, the true go test exit status.'
  [ -r "$from_log" ] || usage_error "--from-log names an unreadable file: $from_log."
else
  [ -z "$status" ] || usage_error '--status goes with --from-log alone.'
  if ! [[ $load_per_cpu =~ ^([0-9]+([.][0-9]*)?|[.][0-9]+)$ ]] || ! awk -v l="$load_per_cpu" 'BEGIN { exit !(l > 0) }'; then
    usage_error '--load-per-cpu takes a number above 0.'
  fi
  wait_for=${ROLE_LANE_FIELD_LOAD_WAIT:-900}
  [[ $wait_for =~ ^[0-9]+$ ]] || usage_error 'ROLE_LANE_FIELD_LOAD_WAIT takes whole seconds.'
fi

# The judge reads the entire process output, including TestMain and cleanup output.
# cmdtest.Run (packages/envoy/internal/cmdtest) reports a failed cleanup unindented, in the text matched below.
# A forced loss is causal only when both preceding witnesses identify every missing event.
# Extra assertion diagnostics are not on that allowlist and make the result inconclusive.
# --from-log may read concatenated process logs, but its supplied status applies to all of them.
judge() {
  local log=$1 go_status=$2 want=$3 first_slot=${4:-1}
  jq -Rn --arg name "$test_name" --arg mode "${ROLE_LANE_FORCED_MODE:-}" --arg cleanup "cmdtest: remove the tests' binaries: " \
    --argjson status "$go_status" --argjson want "$want" --argjson first "$first_slot" '
    def records($prefix):
      to_entries | map(.key as $line | .value |
        capture("^ +[^ ]+[.]go:[0-9]+: " + $prefix + ": (?<json>.*)$")? |
        {line: $line, value: (.json | fromjson?)});
    def diagnostic:
      capture("^ +[^ ]+[.]go:[0-9]+: (?<text>.*)$")? | .text;
    [inputs] as $all |
    (reduce $all[] as $line ({runs: [], prelude: []};
      if $line == ("=== RUN   " + $name) then .runs += [[]]
      elif (.runs | length) == 0 then .prelude += [$line]
      else .runs[-1] += [$line] end)) as $parsed |
    ($parsed.runs | to_entries | map(
      .key as $index | .value as $lines |
      ($lines | records("role lane forcing")) as $witness |
      ($lines | records("role lane receipts")) as $receipts |
      ([$lines[] | diagnostic | capture("^role lane: (?<got>[0-9]+) of (?<total>[0-9]+) messages received$")?]) as $counts |
      ([$lines[] | select(startswith("--- PASS: " + $name + " ("))] | length) as $passes |
      ([$lines[] | select(startswith("--- FAIL: " + $name + " ("))] | length) as $fails |
      ($lines | to_entries | map(select(.value | test("^ +[^ ]+[.]go:[0-9]+: testwait: .*gave up waiting for forward [0-9]+ of the 400 the holder is sent, after [0-9]+")))) as $gather |
      ([$parsed.prelude[] | select(test("^FAIL"))] +
       [($parsed.prelude + $lines)[] | select(test("WARNING: DATA RACE|race detected|^--- SKIP: |^panic: |^fatal error: |no tests to run|^# |\\[build failed\\]") or
        startswith($cleanup) or
        (test("^testwait:") and (test("gave up waiting for forward [0-9]+ of the 400 the holder is sent, after [0-9]+") | not)))]) as $fatal |
      ([$lines[] | diagnostic | select(test("^(role lane: |role lane receipts: |role lane forcing: |[0-9]+ messages: forward latency |p99 verdict \\(reported only\\): |testwait: .*gave up waiting for forward [0-9]+ of the 400 the holder is sent, after [0-9]+|listener [^:]+:$)") | not)]) as $other |
      ($receipts[0].value // {}) as $r |
      (($counts | length) == 1 and $counts[0].total == "400" and
        ($receipts | length) == 1 and $r.published == 400 and
        ($r.received_event_ids | type) == "array" and
        ($r.missing_event_ids | type) == "array" and
        ($r.received_event_ids | length) == $r.received and
        ($counts[0].got | tonumber) == $r.received) as $complete |
      (($witness | length) == 2 and
        ([$witness[].value.listener] | sort) == [0,1] and
        all($witness[]; .value.mode == "lose" and .value.count == 1 and
          (.value.event_id | type) == "string" and (.value.event_id | length) > 0)) as $forced |
      ([$lines[] | select(test("^ok[\\t ]+.*cmd/listener([\\t ]|$)"))] | length) as $ok_summary |
      ([$lines[] | select(test("^FAIL[\\t ]+.*cmd/listener([\\t ]|$)"))] | length) as $fail_summary |
      ([$lines[] | select(test("^--- FAIL: ") and (startswith("--- FAIL: " + $name + " (") | not))] | length) as $other_fails |
      ($complete and $status == 0 and $passes == 1 and $fails == 0 and
        $ok_summary == 1 and ($lines | index("PASS")) != null and
        ([$lines[] | diagnostic | select(startswith("400 messages: forward latency "))] | length) == 1 and
        ($fatal | length) == 0 and ($other | length) == 0 and $other_fails == 0 and
        ($gather | length) == 0 and $r.gather_complete == true and $r.received == 400 and
        ($r.received_event_ids | unique | length) == 400 and ($r.missing_event_ids | length) == 0 and
        ([$lines[] | select(test("^FAIL"))] | length) == 0 and
        (if $mode == "lose" or ($witness | length) > 0 then $forced and
          all($witness[]; .value.event_id as $event | [$r.received_event_ids[] | select(. == $event)] | length == 1)
         else true end)) as $clean |
      ($complete and $status == 1 and $passes == 0 and $fails == 1 and
        $fail_summary == 1 and ($lines | index("FAIL")) != null and
        ($fatal | length) == 0 and ($other | length) == 0 and $other_fails == 0 and
        ($gather | length) == 1 and $r.gather_complete == false and $r.received < 400 and
        ($r.received_event_ids | unique | length) == $r.received and
        ($r.missing_event_ids | unique | length) == (400 - $r.received) and
        ($r.missing_event_ids | length) > 0 and $forced and
        all($witness[]; .line < $gather[0].key) and
        all($receipts[]; .line > $gather[0].key) and
        all($r.missing_event_ids[]; . as $event | any($witness[]; .value.event_id == $event))) as $loss |
      {slot: ($first + $index), status: $status,
       classification: (if $clean then "clean pass" elif $loss then "expected forced loss" else "inconclusive" end),
       received: ($counts[0].got // "missing"), total: ($counts[0].total // "missing"),
       witnesses: $witness, receipts: $receipts,
       p99: [$lines[] | diagnostic | select(test("forward latency |^p99 verdict"))],
       diagnostics: ($fatal + $other + [$gather[].value])}
    )) as $observed |
    ($observed + [range(($observed | length); $want) |
      {slot: ($first + .), status: $status, classification: "inconclusive",
       received: "missing", total: "400", p99: [], diagnostics: ["no named test result"]}]) as $results |
    {processes: $results, scheduled: $want, observed: ($observed | length),
     clean_passes: ([$results[] | select(.classification == "clean pass")] | length),
     expected_losses: ([$results[] | select(.classification == "expected forced loss")] | length),
     inconclusive: ([$results[] | select(.classification == "inconclusive")] | length),
     prelude: $parsed.prelude,
     pass: (($observed | length) == $want and all($results[]; .classification == "clean pass") and
       all($parsed.prelude[]; test("WARNING: DATA RACE|race detected|^FAIL|^panic: |^fatal error: |no tests to run|testwait:") | not))}
    ' <"$log"
}
report() {
  local result=$1
  jq -r '.processes[] | "process \(.slot): \(.classification); status \(.status); \(.received) of \(.total) messages received", ((.p99 // [])[]), ((.diagnostics // [])[] | "diagnostic: " + .)' "$result"
  jq -r '"field shape: \(if .pass then "PASS" else "FAIL" end): \(.clean_passes) clean pass, \(.expected_losses) expected forced loss, \(.inconclusive) inconclusive; \(.observed) of \(.scheduled) scheduled processes"' "$result"
  jq -e '.pass' "$result" >/dev/null
}

if [ -n "$from_log" ]; then
  result=$(mktemp "${TMPDIR:-/tmp}/role-lane-field-parse.XXXXXX") || usage_error 'cannot make parser evidence file.'
  note "judging $from_log, whose go test exited $status; no load measured; classification: $result"
  judge "$from_log" "$status" "$runs" >"$result" || exit 1
  report "$result"
  exit $?
fi
for tool in go nproc tee taskset; do
  command -v "$tool" >/dev/null || usage_error "$tool is required."
done
[ -r /proc/loadavg ] || usage_error '/proc/loadavg is required.'
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/role-lane-field-shape.XXXXXX") || usage_error 'cannot make evidence directory.'
cpus=$(nproc)
loops=()
stop_loops() {
  local pid
  for pid in "${loops[@]}"; do kill "$pid" 2>/dev/null; done
  for pid in "${loops[@]}"; do wait "$pid" 2>/dev/null; done
  loops=()
}
trap stop_loops EXIT
start_loops() {
  local n=$1 i
  for ((i = 0; i < n; i++)); do
    (while :; do :; done) &
    loops+=("$!")
  done
}
per_cpu() {
  local load _
  read -r load _ </proc/loadavg
  awk -v load="$load" -v cpus="$cpus" 'BEGIN { printf "%.3f", load / cpus }'
}
below() { awk -v a="$1" -v b="$load_per_cpu" 'BEGIN { exit !(a < b) }'; }
note "evidence: $work"
{ taskset -pc "$$"; printf 'nproc: %s\n' "$cpus"; } | tee "$work/affinity.log"
printf '%q ' env CGO_ENABLED=1 go test -race -c -o "$work/listener.test" ./cmd/listener/ >"$work/build.command"
printf '\n' >>"$work/build.command"
(cd "$root/packages/envoy" && CGO_ENABLED=1 go test -race -c -o "$work/listener.test" ./cmd/listener/) >"$work/build.log" 2>&1
build_status=$?
printf '%s\n' "$build_status" >"$work/build.status"
if [ "$build_status" -ne 0 ]; then
  cat "$work/build.log"
  note "field shape: FAIL: test packages did not build, status $build_status"
  exit 1
fi
first=$(awk -v l="$load_per_cpu" -v c="$cpus" 'BEGIN { n = l * c; if (n > int(n)) n = int(n) + 1; print n }')
start_loops "$first"
cap=$((4 * first))
give_up=$((SECONDS + wait_for))
while below "$(per_cpu)" && [ "$SECONDS" -lt "$give_up" ]; do
  sleep 10
  if below "$(per_cpu)" && [ $((${#loops[@]} + cpus)) -le "$cap" ]; then start_loops "$cpus"; fi
done
start=$(per_cpu)
note "load at the start: $start for each of $cpus CPUs, L $load_per_cpu, ${#loops[@]} busy loops" | tee "$work/load.log"
if below "$start"; then
  note "field shape: FAIL: start load $start is below $load_per_cpu"
  exit 1
fi
: >"$work/go-test.log"
: >"$work/processes.jsonl"
for ((slot = 1; slot <= runs; slot++)); do
  log=$work/process-$slot.log
  command=(env CGO_ENABLED=1 ROLE_LANE_P99_REPORT_ONLY=1 "ROLE_LANE_FORCED_MODE=${ROLE_LANE_FORCED_MODE:-}" "GOFLAGS=${GOFLAGS:-}" go test -count=1 -race -timeout 40m -v -run "^${test_name}\$" ./cmd/listener/)
  { printf 'cd %q && ' "$root/packages/envoy"; printf '%q ' "${command[@]}"; printf '\n'; } >"$work/process-$slot.command"
  note "scheduled process $slot of $runs; command: $work/process-$slot.command"
  (cd "$root/packages/envoy" && exec "${command[@]}") 2>&1 | tee "$log"
  go_status=${PIPESTATUS[0]}
  printf '%s\n' "$go_status" >"$work/process-$slot.status"
  cat "$log" >>"$work/go-test.log"
  if ! judge "$log" "$go_status" 1 "$slot" >"$work/process-$slot.json"; then
    jq -n --argjson slot "$slot" --argjson status "$go_status" \
      '{processes:[{slot:$slot,status:$status,classification:"inconclusive",diagnostics:["parser failed"]}],pass:false}' >"$work/process-$slot.json"
  fi
  report "$work/process-$slot.json" || : # Classify every scheduled slot, without retrying failures.
  jq -c --arg log "$log" --arg command "$work/process-$slot.command" --argjson slot "$slot" --argjson status "$go_status" \
    '(if (.processes | length) == 1 then .processes[0] else {slot:$slot,status:$status,classification:"inconclusive",diagnostics:["missing or multiple test results"]} end) | . + {log:$log,command:$command}' \
    "$work/process-$slot.json" >>"$work/processes.jsonl"
done
end=$(per_cpu)
note "load at the end: $end for each of $cpus CPUs, L $load_per_cpu, ${#loops[@]} busy loops" | tee -a "$work/load.log"
stop_loops
load_ok=true
if below "$end"; then load_ok=false; fi
jq -s --argjson runs "$runs" --argjson load_ok "$load_ok" '
  {processes: ., scheduled: $runs, observed: length,
   clean_passes: ([.[] | select(.classification == "clean pass")] | length),
   expected_losses: ([.[] | select(.classification == "expected forced loss")] | length),
   inconclusive: ([.[] | select(.classification == "inconclusive")] | length),
   pass: ($load_ok and length == $runs and all(.[]; .classification == "clean pass"))}
' "$work/processes.jsonl" >"$work/summary.json"
report "$work/summary.json"
