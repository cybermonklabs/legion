#!/usr/bin/env bash
set -euo pipefail

runfiles=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
check=$runfiles/packages/envoy/scripts/required_cases_check
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/required-cases.XXXXXX")
trap 'rm -rf "$work"' EXIT

export TEST_UNDECLARED_OUTPUTS_DIR=$work/outputs GO_TEST_WRAP_TESTV=1
export TEST_TARGET=//packages/envoy/internal/dispatch/api:api_norace_test
unset GO_TEST_SHARD_TESTS GO_TEST_DECLARED_TESTS LEGION_GO_SHARD_FILTER

expect() {
  local name=$1 want=$2 message=$3 ran=$4 status=0 test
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
  "$check" "$work/log" "$@" >"$work/output" 2>&1 || status=$?
  if [[ $status != "$want" ]] || ! grep -qF -- "$message" "$work/output"; then
    printf 'required-cases-check.test: %s: status %s, want %s with %q in:\n' "$name" "$status" "$want" "$message" >&2
    cat "$work/output" >&2
    exit 1
  fi
  printf 'required-cases-check.test: %s: ok\n' "$name"
}

runfiles_without() {
  local srcdir=$1 file=$2
  mkdir -p "$srcdir/_main"
  cp -RL "$runfiles/." "$srcdir/_main/"
  rm "$srcdir/_main/$file"
}

skips=packages/envoy/scripts/database-skips.sh
printf '%s\n' '["github.com/sjawhar/envoy/internal/dispatch/api", "TestAllowedToSkip", "is a skip the expected skips allow"]' >"$work/expected-skips"
runfiles_without "$work/own-skips" "$skips"
printf '#!/usr/bin/env bash\nexec %q --expected-skips %q "$@"\n' "$runfiles/$skips" "$work/expected-skips" >"$work/own-skips/_main/$skips"
chmod +x "$work/own-skips/_main/$skips"

both='^(TestFirst|TestSecond)$'
expect 'both ran' 0 'each of the 2 listed tests ran once' 'TestSecond TestFirst' -test.paniconexit0 -test.run "$both"
expect 'both ran, one argument' 0 'each of the 2 listed tests ran once' 'TestFirst TestSecond' "-test.run=$both" -test.timeout 30s
TEST_SRCDIR=$work/own-skips expect 'an allowed skip' 0 'each of the 2 listed tests ran once' 'TestFirst TestAllowedToSkip:SKIP' -test.run '^(TestFirst|TestAllowedToSkip)$'
expect 'another skip' 1 'SKIP github.com/sjawhar/envoy/internal/dispatch/api TestSecond' 'TestFirst TestSecond:SKIP' -test.run "$both"
expect 'one missing' 1 '< TestSecond' 'TestFirst' -test.run "$both"
expect 'one unlisted' 1 '> TestThird' 'TestFirst TestSecond TestThird' -test.run "$both"
expect 'one run twice' 1 '> TestSecond' 'TestFirst TestSecond TestSecond' -test.run "$both"
expect 'two selections' 1 'want one -test.run, got 2' 'TestFirst TestSecond' -test.run "$both" "--test.run=$both"
expect 'no selection' 1 'want one -test.run, got 0' 'TestFirst TestSecond'
expect 'a pattern' 1 '-test.run lists no whole test names: ^Test.*$' 'TestFirst TestSecond' -test.run '^Test.*$'
printf '{"complete":true}\n' >"$work/extra-record"
expect 'two records' 1 'want one case record' 'TestFirst TestSecond' -test.run "$both"
mkdir -p "$work/host-jq"
printf '#!/usr/bin/env bash\ntouch %q\necho "the host jq ran: $*" >&2\nexit 97\n' "$work/host-jq/ran" >"$work/host-jq/jq"
chmod +x "$work/host-jq/jq"
PATH="$work/host-jq:$PATH" expect 'a host jq first on PATH' 0 'each of the 2 listed tests ran once' 'TestFirst TestSecond' -test.run "$both"
runfiles_without "$work/no-pinned-jq" packages/envoy/scripts/pinned-jq/jq
TEST_SRCDIR=$work/no-pinned-jq PATH="$work/host-jq:$PATH" expect 'no pinned jq' 1 "no jq at $work/no-pinned-jq/_main/packages/envoy/scripts/pinned-jq/jq:" 'TestFirst TestSecond' -test.run "$both"
if [[ -e $work/host-jq/ran ]]; then
  echo 'required-cases-check.test: the jq of the incoming PATH ran' >&2
  exit 1
fi
echo 'required-cases-check.test: no jq of the incoming PATH ran: ok'

printf '=== RUN   TestFirst\n--- PASS: TestFirst (0.00s)\n=== RUN   TestSecond\n--- PASS: TestSecond (0.00s)\nPASS\n' >"$work/log"
rm -rf "$work/outputs"
mkdir -p "$work/outputs/casecap"
printf '{"case":"TestFirst","status":"pass","seconds":0}\n{"complete":true}\n' >"$work/outputs/casecap/go-1.jsonl"
if "$check" "$work/log" -test.run "$both" >"$work/output" 2>&1 || ! grep -qF '< TestSecond' "$work/output"; then
  echo 'required-cases-check.test: printed result lines stood in for a test the case record does not hold' >&2
  exit 1
fi
echo 'required-cases-check.test: printed result lines: ok'
