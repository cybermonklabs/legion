#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
test2json=$(realpath "${1:?usage: required-cases-check.test.sh <test2json>}")
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/required-cases.XXXXXX")
trap 'rm -rf "$work"' EXIT

mkdir -p "$work/runfiles/_main/bazel/go" "$work/runfiles/_main/packages/envoy/scripts"
ln -s "$test2json" "$work/runfiles/_main/bazel/go/test2json"
ln -s "$scripts/database-skips-check.sh" "$scripts/pinned-jq" "$work/runfiles/_main/packages/envoy/scripts/"
# The real EXPECTED_SKIPS holds no line of the API package, so the allowed skip is this test's own
# line, which the checker reads in place of the table (--expected-skips).
allowed=TestAnAllowedSkip
printf '["github.com/sjawhar/envoy/internal/dispatch/api", "%s", "is the allowed skip of this test"]\n' "$allowed" >"$work/expected-skips"
printf '#!/usr/bin/env bash\nexec %q --expected-skips %q "$@"\n' "$scripts/database-skips.sh" "$work/expected-skips" \
  >"$work/runfiles/_main/packages/envoy/scripts/database-skips.sh"
chmod +x "$work/runfiles/_main/packages/envoy/scripts/database-skips.sh"
export TEST_SRCDIR=$work/runfiles TEST_UNDECLARED_OUTPUTS_DIR=$work/outputs GO_TEST_WRAP_TESTV=1
export TEST_TARGET=//packages/envoy/internal/dispatch/api:api_norace_test
unset GO_TEST_SHARD_TESTS GO_TEST_DECLARED_TESTS LEGION_GO_SHARD_FILTER REQUIRED_CASES

check() {
  local name=$1 want=$2 message=$3 status=0
  shift 3
  "$@" >"$work/output" 2>&1 || status=$?
  if [[ $status != "$want" ]] || ! grep -qF -- "$message" "$work/output"; then
    printf 'required-cases-check.test: %s: status %s, want %s with %q in:\n' "$name" "$status" "$want" "$message" >&2
    cat "$work/output" >&2
    exit 1
  fi
  printf 'required-cases-check.test: %s: ok\n' "$name"
}

expect() {
  local name=$1 want=$2 message=$3 ran=$4 test
  shift 4
  rm -rf "$work/outputs"
  mkdir -p "$work/outputs/casecap"
  : >"$work/log"
  for test in $ran; do
    printf '{"case":"%s","status":"%s","seconds":0}\n' "${test%:*}" "$([[ $test == *:SKIP ]] && echo skip || echo pass)" >>"$work/outputs/casecap/go-1.jsonl"
    printf '=== RUN   %s\n--- %s: %s (0.00s)\n' "${test%:*}" "$([[ $test == *:SKIP ]] && echo SKIP || echo PASS)" "${test%:*}" >>"$work/log"
  done
  printf '{"complete":true}\n' >>"$work/outputs/casecap/go-1.jsonl"
  printf 'PASS\n' >>"$work/log"
  [[ ! -e $work/extra-record ]] || mv "$work/extra-record" "$work/outputs/casecap/go-2.jsonl"
  check "$name" "$want" "$message" bash "$scripts/required-cases-check.sh" "$work/log" "$@"
}

both='^(TestFirst|TestSecond)$'
expect 'both ran' 0 'each of the 2 listed tests ran once' 'TestSecond TestFirst' -test.paniconexit0 -test.run "$both"
expect 'both ran, one argument' 0 'each of the 2 listed tests ran once' 'TestFirst TestSecond' "-test.run=$both" -test.timeout 30s
expect 'an allowed skip' 0 'each of the 2 listed tests ran once' "TestFirst $allowed:SKIP" -test.run "^(TestFirst|$allowed)\$"
expect 'another skip' 1 'SKIP github.com/sjawhar/envoy/internal/dispatch/api TestSecond' 'TestFirst TestSecond:SKIP' -test.run "$both"
expect 'one missing' 1 '< TestSecond' 'TestFirst' -test.run "$both"
expect 'one unlisted' 1 '> TestThird' 'TestFirst TestSecond TestThird' -test.run "$both"
expect 'one run twice' 1 '> TestSecond' 'TestFirst TestSecond TestSecond' -test.run "$both"
expect 'two selections' 1 'want one -test.run, got 2' 'TestFirst TestSecond' -test.run "$both" "--test.run=$both"
expect 'no selection' 1 'want one -test.run, got 0' 'TestFirst TestSecond'
expect 'a pattern' 1 '-test.run lists no whole test names: ^Test.*$' 'TestFirst TestSecond' -test.run '^Test.*$'
printf '{"complete":true}\n' >"$work/extra-record"
expect 'two records' 1 'want one case record' 'TestFirst TestSecond' -test.run "$both"
export REQUIRED_CASES='TestSecond TestFirst'
expect 'the required tests' 0 'each of the 2 listed tests ran once' 'TestFirst TestSecond' -test.run "$both"
expect 'a test the part does not require' 1 'not the tests REQUIRED_CASES names: TestSecond TestFirst' 'TestFirst TestThird' -test.run '^(TestFirst|TestThird)$'
expect 'a required test left out' 1 'not the tests REQUIRED_CASES names' 'TestFirst' -test.run '^(TestFirst)$'
export REQUIRED_CASES=' '
expect 'no required test' 1 'REQUIRED_CASES names no test' 'TestFirst TestSecond' -test.run "$both"
unset REQUIRED_CASES

printf '=== RUN   TestFirst\n--- PASS: TestFirst (0.00s)\n=== RUN   TestSecond\n--- PASS: TestSecond (0.00s)\nPASS\n' >"$work/log"
rm -rf "$work/outputs"
mkdir -p "$work/outputs/casecap"
printf '{"case":"TestFirst","status":"pass","seconds":0}\n{"complete":true}\n' >"$work/outputs/casecap/go-1.jsonl"
if bash "$scripts/required-cases-check.sh" "$work/log" -test.run "$both" >"$work/output" 2>&1 || ! grep -qF '< TestSecond' "$work/output"; then
  echo 'required-cases-check.test: printed result lines stood in for a test the case record does not hold' >&2
  exit 1
fi
echo 'required-cases-check.test: printed result lines: ok'

import=github.com/sjawhar/envoy/internal/dispatch/api
parent=TestWithAListedSubtestSkip
printf '["%s", "%s/the_listed_row", "is the allowed subtest skip of this test"]\n' "$import" "$parent" >>"$work/expected-skips"
skips=$work/runfiles/_main/packages/envoy/scripts/database-skips.sh

subtests() {
  local sub
  printf '=== RUN   %s\n' "$parent"
  for sub; do printf '=== RUN   %s/%s\n' "$parent" "$sub"; done
  printf -- '--- PASS: %s (0.00s)\n' "$parent"
  for sub; do printf -- '    --- SKIP: %s/%s (0.00s)\n' "$parent" "$sub"; done
  printf 'PASS\n'
}

rm -rf "$work/outputs"
mkdir -p "$work/outputs/casecap"
printf '{"case":"%s","status":"pass","seconds":0}\n{"complete":true}\n' "$parent" >"$work/outputs/casecap/go-1.jsonl"
subtests the_listed_row >"$work/log"
check 'a listed subtest skip in a named run' 0 'database_skips=0' \
  bash "$scripts/required-cases-check.sh" "$work/log" -test.run "^($parent)\$"
subtests the_listed_row another_row >"$work/log"
check 'another subtest skip in a named run' 1 "SKIP $import $parent/another_row" \
  bash "$scripts/required-cases-check.sh" "$work/log" -test.run "^($parent)\$"

printf '=== RUN   TestFirst\n--- PASS: TestFirst (0.00s)\nPASS\n' | "$test2json" -p "$import" >"$work/first.json"
printf '%s\n' "$allowed" "$parent" >"$work/left-out"
printf 'TestFirst\n' >"$work/shard"
printf '%s\n' TestFirst "$allowed" "$parent" >"$work/declared"
check 'a listed subtest of a test -skip leaves out' 0 'database_skips=0' \
  "$skips" --report "$work/first.json" --package "$import" "-skip=^($allowed|$parent)\$"
check 'a listed subtest of an excluded test' 0 'database_skips=0' \
  "$skips" --report "$work/first.json" --package "$import" --excluded "$work/left-out"
check 'a listed subtest of a test in another shard' 0 'database_skips=0' \
  "$skips" --report "$work/first.json" --package "$import" --shard "$work/shard" "$work/declared"
