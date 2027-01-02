#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
test2json=$(realpath "${1:?usage: required-cases-check.test.sh <test2json>}")
selector=$(realpath "${2:?usage: required-cases-check.test.sh <test2json> <testselect>}")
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
unset GO_TEST_SHARD_TESTS GO_TEST_DECLARED_TESTS LEGION_GO_SHARD_FILTER REQUIRED_CASES GO_TEST_DISJOINT_SELECTION
export GO_TEST_SELECTED_TESTS="$work/selected" GO_TEST_REQUIRED_TESTS="$work/required" GO_TEST_EFFECTIVE_SKIP=
export GO_TEST_CHECK_CASE_RECORD="$work/outputs/casecap/go-1.jsonl"
printf '%s\n' TestFirst TestSecond >"$GO_TEST_REQUIRED_TESTS"
cp "$GO_TEST_REQUIRED_TESTS" "$GO_TEST_SELECTED_TESTS"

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
  bash "$scripts/required-cases-check.sh" "$work/log" "$@" >"$work/output" 2>&1 || status=$?
  if [[ $status != "$want" ]] || ! grep -qF -- "$message" "$work/output"; then
    printf 'required-cases-check.test: %s: status %s, want %s with %q in:\n' "$name" "$status" "$want" "$message" >&2
    cat "$work/output" >&2
    exit 1
  fi
  printf 'required-cases-check.test: %s: ok\n' "$name"
}

both='^(TestFirst|TestSecond)$'
expect 'both ran' 0 'each of the 2 listed tests ran once' 'TestSecond TestFirst' -test.paniconexit0 -test.run "$both"
expect 'arguments after the terminator' 0 'each of the 2 listed tests ran once' 'TestFirst TestSecond' -- "-test.run=^TestThird$"
printf '%s\n' TestFirst "$allowed" >"$GO_TEST_REQUIRED_TESTS"
cp "$GO_TEST_REQUIRED_TESTS" "$GO_TEST_SELECTED_TESTS"
expect 'an allowed skip' 0 'each of the 2 listed tests ran once' "TestFirst $allowed:SKIP"
printf '%s\n' TestFirst TestSecond >"$GO_TEST_REQUIRED_TESTS"
cp "$GO_TEST_REQUIRED_TESTS" "$GO_TEST_SELECTED_TESTS"
expect 'another skip' 1 'SKIP github.com/sjawhar/envoy/internal/dispatch/api TestSecond' 'TestFirst TestSecond:SKIP' -test.run "$both"
expect 'one missing' 1 '< TestSecond' 'TestFirst' -test.run "$both"
GO_TEST_DISJOINT_SELECTION=true expect 'proof cannot waive a required case' 1 '< TestFirst' '' -test.run "$both"
expect 'one unlisted' 1 '> TestThird' 'TestFirst TestSecond TestThird' -test.run "$both"
expect 'one run twice' 1 '> TestSecond' 'TestFirst TestSecond TestSecond' -test.run "$both"
GO_TEST_SELECTED_TESTS="$work/missing" expect 'no effective plan' 1 'supplied no effective selection' 'TestFirst TestSecond'
GO_TEST_REQUIRED_TESTS="$work/missing" expect 'no declared case' 1 'declares no required case' 'TestFirst TestSecond'
printf '{"complete":true}\n' >"$work/extra-record"
expect 'two records' 1 'want one case record' 'TestFirst TestSecond' -test.run "$both"
export REQUIRED_CASES='TestSecond TestFirst'
expect 'the required tests' 0 'each of the 2 listed tests ran once' 'TestFirst TestSecond' -test.run "$both"
expect 'a test the part does not require' 1 '> TestThird' 'TestFirst TestThird'
expect 'a required test left out' 1 '< TestSecond' 'TestFirst'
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

failures=0
expect_skip_check() {
  local name=$1 want=$2 message=$3 status=0
  shift 3
  "$@" >"$work/skip-check.out" 2>&1 || status=$?
  if [[ $status == "$want" ]] && grep -qF "$message" "$work/skip-check.out"; then
    printf 'PASS %s\n' "$name"
  else
    printf 'FAIL %s: status %s, want %s with %q in:\n' "$name" "$status" "$want" "$message"
    cat "$work/skip-check.out"
    failures=$((failures + 1))
  fi
}

export TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs"
: >"$GO_TEST_SELECTED_TESTS"
printf '{"complete":true}\n' >"$work/empty.jsonl"
database_check=(bash "$scripts/database-skips-check.sh" "$work/empty.log" -test.run '^(TestFirst)$')
printf 'PASS\n' >"$work/empty.log"
GO_TEST_DISJOINT_SELECTION=true GO_TEST_CHECK_CASE_RECORD="$work/empty.jsonl" \
  expect_skip_check json-proven-empty 0 database_skips=0 "${database_check[@]}"
expect_skip_check json-unexplained-empty 1 'holds no test' "${database_check[@]}"
printf '=== RUN   TestFirst\n--- PASS: TestFirst (0.00s)\nPASS\n' >"$work/empty.log"
GO_TEST_DISJOINT_SELECTION=true GO_TEST_CHECK_CASE_RECORD="$work/empty.jsonl" \
  expect_skip_check json-case-contradicts-proof 1 'disjoint selection' "${database_check[@]}"
printf 'PASS\n' >"$work/package-pass.log"
GO_TEST_DISJOINT_SELECTION=true expect_skip_check json-record-contradicts-proof 1 'case record' \
  bash "$scripts/database-skips-check.sh" "$work/package-pass.log" -test.run '^(TestFirst)$'

mkdir -p "$work/xml-runfiles/_main/packages/envoy/scripts"
ln -s "$scripts/database-skips.sh" "$work/xml-runfiles/_main/packages/envoy/scripts/database-skips.sh"
export TEST_SRCDIR="$work/xml-runfiles" TEST_TARGET=//packages/envoy/internal/dispatch/api/tests/workflow:without_database_test
export XML_OUTPUT_FILE="$work/test.xml"
xml_check=(bash "$scripts/api-no-database-skips.sh" "$work/empty.log" -test.run '^(TestFirst)$')
printf 'PASS\n' >"$work/empty.log"
printf '<testsuites></testsuites>\n' >"$XML_OUTPUT_FILE"
printf '<testsuites><testsuite tests="1" failures="1"/></testsuites>\n' >"$work/contradiction.xml"
GO_TEST_DISJOINT_SELECTION=true GO_TEST_CHECK_CASE_RECORD="$work/empty.jsonl" XML_OUTPUT_FILE="$work/contradiction.xml" \
  expect_skip_check xml-suite-count-contradicts-proof 2 'disjoint selection' "${xml_check[@]}"
GO_TEST_DISJOINT_SELECTION=true GO_TEST_CHECK_CASE_RECORD="$work/empty.jsonl" \
  expect_skip_check xml-proven-empty 0 database_skips=0 "${xml_check[@]}"
expect_skip_check xml-unexplained-empty 2 'holds no test' "${xml_check[@]}"
printf '=== RUN   TestFirst\n--- PASS: TestFirst (0.00s)\nPASS\n' >"$work/empty.log"
printf '<testsuites><testsuite><testcase name="TestFirst"/></testsuite></testsuites>\n' >"$XML_OUTPUT_FILE"
GO_TEST_DISJOINT_SELECTION=true GO_TEST_CHECK_CASE_RECORD="$work/empty.jsonl" \
  expect_skip_check xml-case-contradicts-proof 2 'disjoint selection' "${xml_check[@]}"

wrapper=$(realpath "$scripts/../../../bazel/go/wrapper.sh")
printf '#!/bin/sh\nexit 0\n' >"$work/cap"
chmod +x "$work/cap"
cat >"$work/inner" <<'SH'
#!/bin/sh
if [ -n "${LEGION_GO_TEST_INVENTORY:-}" ]; then
  printf '%s\n' '{"Tests":["TestFirst","TestOther"],"Shard":["TestFirst","TestOther"],"Flags":{}}' \
    >"$LEGION_GO_TEST_INVENTORY/inventory.json"
  exit 0
fi
printf '=== RUN   TestFirst\n--- PASS: TestFirst (0.00s)\nPASS\n'
printf '{"case":"TestFirst","status":"pass","seconds":0}\n{"complete":true}\n' >"$LEGION_GO_CASE_RECORD"
printf '<testsuites><testsuite tests="1" failures="0"><testcase name="TestFirst"/></testsuite></testsuites>\n' >"$XML_OUTPUT_FILE"
SH
chmod +x "$work/inner"
wrapped_check() {
  local checker=$1
  shift
  rm -rf "$work/wrapped"
  local runfiles="$work/runfiles"
  if [[ $checker == api-no-database-skips.sh ]]; then
    runfiles="$work/xml-runfiles"
  fi
  mkdir -p "$work/wrapped/casecap"
  env TEST_SRCDIR="$runfiles" TEST_TARGET=//packages/envoy/internal/dispatch/api/tests/workflow:without_database_test \
    TEST_UNDECLARED_OUTPUTS_DIR="$work/wrapped" XML_OUTPUT_FILE="$work/wrapped/test.xml" \
    LEGION_CASE_CAP_TARGET=//fixture:go_test LEGION_CASE_CAPS=default LEGION_CASE_CAP_CHECK=cap \
    LEGION_GO_CASE_RUNFILES="$work" LEGION_GO_TARGET_ARG_COUNT=2 TESTBRIDGE_TEST_ONLY=TestFirst \
    LEGION_GO_TESTSELECT="$selector" \
    GO_TEST_SELECTED_TESTS=/missing GO_TEST_EFFECTIVE_SKIP=invalid \
    "$wrapper" --check "$scripts/$checker" "$work/inner" -test.run '^(TestFirst)$' "$@"
}
expect_skip_check wrapper-to-xml-checker 0 database_skips=0 wrapped_check api-no-database-skips.sh
expect_skip_check wrapper-to-json-checker 0 database_skips=0 wrapped_check database-skips-check.sh \
  -- -test.run '^TestOther$'
REQUIRED_CASES=TestFirst expect_skip_check wrapper-to-required-checker 0 'each of the 1 listed tests ran once' \
  wrapped_check required-cases-check.sh -- -test.run '^TestOther$'
[[ $failures == 0 ]]
