#!/usr/bin/env bash
set -euo pipefail

checker=${1:?pass the required-test checker}
work=${TEST_TMPDIR:?}
log=$work/required-go-test.log
export LEGION_REQUIRED_GO_SUBTESTS=$'held_open\nafter_end'

fixture() {
  printf '%s\n' '=== RUN   TestSelected' '=== RUN   TestSelected/held_open' \
    '=== RUN   TestSelected/after_end' '--- PASS: TestSelected (0.00s)' "$@" PASS >"$log"
}

expect_status() {
  local want=$1 scenario=$2 got=0
  shift 2
  "$checker" "$log" "$@" >"$work/required-go-test-check.log" 2>&1 || got=$?
  if [[ $got != "$want" ]]; then
    printf 'FAIL: %s: checker exited %s, want %s\n' "$scenario" "$got" "$want" >&2
    cat "$work/required-go-test-check.log" >&2
    exit 1
  fi
  printf 'PASS: %s\n' "$scenario"
}

held='    --- PASS: TestSelected/held_open (0.00s)'
after='    --- PASS: TestSelected/after_end (0.00s)'
fixture "$held" "$after"
expect_status 0 'bare exact selector attributes all terminals' -test.run '^TestSelected$'
expect_status 0 'grouped exact selector attributes all terminals' '-test.run=^(TestSelected)$'

for invalid in 'TestSelected' '^Test.*$' '^(TestSelected|TestOther)$' \
  '^TestSelected$/^held_open$' '^(TestSelected$' '^TestSelected)$'; do
  expect_status 2 "non-singleton selector refused: $invalid" -test.run "$invalid"
done

fixture "$after" '    --- PASS: TestSelected/held_open_extra (0.00s)'
expect_status 1 'a similarly named child cannot replace a missing terminal' -test.run '^(TestSelected)$'
fixture "$held"
expect_status 1 'the second required child cannot be omitted' -test.run '^(TestSelected)$'
fixture '    --- SKIP: TestSelected/held_open (0.00s)' "$after"
expect_status 1 'skipped terminal refused' -test.run '^(TestSelected)$'
fixture '    --- FAIL: TestSelected/held_open (0.00s)' "$after"
expect_status 1 'failed terminal refused' -test.run '^(TestSelected)$'
fixture "$held" "$held" "$after"
expect_status 1 'duplicate passing terminal refused' -test.run '^(TestSelected)$'
