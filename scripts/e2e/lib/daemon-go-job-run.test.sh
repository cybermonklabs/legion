#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/daemon-go-job-run.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
# shellcheck source=scripts/e2e/lib/daemon-go-job-run.sh
source "$here/daemon-go-job-run.sh"

failed=0
expect() {
  local label=$1 got=$2 want=$3
  if [[ $got == "$want" ]]; then
    printf 'PASS %s\n' "$label"
  else
    printf 'FAIL %s: got %q, want %q\n' "$label" "$got" "$want" >&2
    failed=1
  fi
}

event() {
  jq -cn --arg action "$1" --arg test "$2" --arg output "${3:-}" '
    {Time: "2026-12-23T19:00:00Z", Action: $action, Package: "example.com/widget"}
    + (if $test == "" then {} else {Test: $test} end)
    + (if $action == "output" then {Output: $output} else {} end)'
}

{
  event start ''
  event run TestPasses
  event output TestPasses $'=== RUN   TestPasses\n'
  event pass TestPasses
  event run TestFails
  event output TestFails $'=== RUN   TestFails\n'
  event output TestFails $'    widget_test.go:12: want 3, got 2\n'
} >"$scratch/before"
{
  event output TestFails $'--- FAIL: TestFails (0.00s)\n'
  event fail TestFails
  event output TestLong "$(printf '%*s' 20000 '' | tr ' ' x)"
  printf 'FAIL\texample.com/widget\t0.012s\n'
  event fail ''
} >"$scratch/after"
cat "$scratch/before" "$scratch/after" >"$scratch/emitted"

fake_go() {
  cat "$scratch/before"
  sleep 2
  cat "$scratch/after"
  return 1
}

log=$scratch/step.log
status=''
daemon_go_run_tests "$log" "$scratch/step.stderr.log" fake_go >"$scratch/stdout"

expect "the step's exit status is go test's" "$status" 1
expect 'the step log holds every line as go test printed it' "$(cmp -s "$log" "$scratch/emitted" && echo same)" same
expect 'each stdout line is one JSON array' \
  "$(jq -s 'all(type == "array")' "$scratch/stdout" 2>&1)" true

unpack='if type == "array" then .[] else . end'
expect 'unpacking the arrays gives back every line in order' \
  "$(jq -c "$unpack" "$scratch/stdout" 2>&1)" "$(jq -cR 'fromjson? // .' "$scratch/emitted")"
expect "the failing test's own output is in the stdout" \
  "$(jq -r "$unpack"' | select(type == "object" and .Test == "TestFails" and .Action == "output") | .Output' "$scratch/stdout" 2>&1)" \
  $'=== RUN   TestFails\n\n    widget_test.go:12: want 3, got 2\n\n--- FAIL: TestFails (0.00s)'
expect "the failing test's fail event is in the stdout" \
  "$(jq -c "$unpack"' | select(type == "object" and .Test == "TestFails" and .Action == "fail") | .Action' "$scratch/stdout" 2>&1)" '"fail"'

emitted=$(wc -l <"$scratch/emitted")
lines=$(wc -l <"$scratch/stdout")
expect 'stdout batches the events into fewer lines' "$((lines < emitted))" 1
expect 'the events before a pause of more than a second are a batch of their own' \
  "$(head -n 1 "$scratch/stdout" | jq -c "$unpack" 2>&1)" "$(jq -c . "$scratch/before")"
expect 'only a line that holds one event is longer than 15,000 bytes' \
  "$(jq -c 'select(length > 1)' "$scratch/stdout" | awk 'length > 15000' | wc -l)" 0

exit "$failed"
