#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../../.." && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/required-parents.XXXXXX")
trap 'rm -rf "$work"' EXIT

red_control=0
if [[ ${1:-} == --red-control ]]; then
  red_control=1
  shift
fi
cap_check=${1:-$root/bazel/casecap/check}
test2json=${2:-$root/bazel/go/test2json}
generated_check=${3:-}
if [[ -n $generated_check ]]; then
  generated_check=$(cd "$(dirname "$generated_check")" && pwd)/$(basename "$generated_check")
fi
[[ -x $cap_check && -x $test2json ]] || {
  printf 'usage: required-parents.test.sh [--red-control] <casecap checker> <test2json> [generated check]\n' >&2
  exit 2
}
cap_check=$(cd "$(dirname "$cap_check")" && pwd)/$(basename "$cap_check")
test2json=$(cd "$(dirname "$test2json")" && pwd)/$(basename "$test2json")

mkdir -p "$work/runfiles/_main/bazel/go" "$work/runfiles/_main/packages/envoy/scripts"
ln -s "$test2json" "$work/runfiles/_main/bazel/go/test2json"
ln -s "$cap_check" "$work/runfiles/cap-check"
for file in database-skips-check.sh database-skips.sh; do
  ln -s "$script_dir/$file" "$work/runfiles/_main/packages/envoy/scripts/$file"
done
export REQUIRED_PARENTS_FIXTURE_WORK=$work
export REQUIRED_PARENTS_FIXTURE_CHECK=$script_dir/database-skips-check.sh
export REQUIRED_PARENTS_FIXTURE_GENERATED=$generated_check
export REQUIRED_PARENTS_FIXTURE_RUNFILES=${TEST_SRCDIR:-}
export TEST_SRCDIR=$work/runfiles LEGION_GO_CASE_RUNFILES=$work/runfiles
export TEST_TARGET=//packages/envoy/internal/dispatch/api:api_norace_test
export LEGION_CASE_CAP_TARGET=$TEST_TARGET LEGION_CASE_CAPS=default LEGION_CASE_CAP_CHECK=cap-check
export GO_TEST_WRAP_TESTV=1 TESTBRIDGE_TEST_ONLY=
unset CI LEGION_DEADLINE_END GO_TEST_SHARD_TESTS GO_TEST_DECLARED_TESTS LEGION_GO_SHARD_FILTER

cat >"$work/check" <<'SH'
#!/usr/bin/env bash
if [[ ${REQUIRED_PARENTS_FIXTURE_LEGACY:-0} == 1 ]]; then
  exec "$REQUIRED_PARENTS_FIXTURE_CHECK" "$@"
fi
if [[ ${REQUIRED_PARENTS_FIXTURE_USE_GENERATED:-0} == 1 ]]; then
  TEST_SRCDIR=$REQUIRED_PARENTS_FIXTURE_RUNFILES exec "$REQUIRED_PARENTS_FIXTURE_GENERATED" "$@"
fi
exec "$REQUIRED_PARENTS_FIXTURE_CHECK" --required-parents "$REQUIRED_PARENTS_FIXTURE_WORK/parents.json" -- "$@"
SH
cat >"$work/inner" <<'SH'
#!/usr/bin/env bash
cat "$REQUIRED_PARENTS_FIXTURE_WORK/input.log"
if [[ ${REQUIRED_PARENTS_FIXTURE_CAP:-complete} == complete ]]; then
  printf '%s\n' '{"case":"TestFirst","status":"pass","seconds":0}' '{"complete":true}' >"$LEGION_GO_CASE_RECORD"
elif [[ $REQUIRED_PARENTS_FIXTURE_CAP == over ]]; then
  printf '%s\n' '{"case":"TestFirst","status":"pass","seconds":61}' '{"complete":true}' >"$LEGION_GO_CASE_RECORD"
fi
exit "${REQUIRED_PARENTS_FIXTURE_STATUS:-0}"
SH
chmod +x "$work/check" "$work/inner"
printf '%s\n' '["TestFirst","TestSecond"]' >"$work/parents.json"
pattern='^(TestFirst|TestSecond)$'
first=$'=== RUN   TestFirst\n--- PASS: TestFirst (0.00s)'
second=$'=== RUN   TestSecond\n--- PASS: TestSecond (0.00s)'
complete=$first$'\n'$second$'\nPASS'

invoke() {
  local name=$1
  shift
  mkdir -p "$work/$name/casecap"
  TEST_UNDECLARED_OUTPUTS_DIR=$work/$name TEST_TMPDIR=$work \
    "$root/bazel/go/wrapper.sh" --check "$work/check" "$work/inner" "$@"
}

expect_status() {
  local want=$1 name=$2 input=$3 status=0
  shift 3
  printf '%s\n' "$input" >"$work/input.log"
  invoke "$name" "$@" >"$work/output" 2>&1 || status=$?
  if [[ $want == refuse && $status != 0 ]]; then
    if [[ $status != 1 && $status != 2 ]] || ! grep -Eq 'required-parents:|^database-skips.sh:|^database_skips=UNKNOWN$|^SKIP github.com/sjawhar/envoy/|^FAIL( github.com/sjawhar/envoy/|$)|case cap instrumentation:|took 61 s; cap 60 s' "$work/output"; then
      cat "$work/output" >&2
      printf 'required-parents.test: %s: unrelated refusal (status %s)\n' "$name" "$status" >&2
      exit 1
    fi
  fi
  if [[ $red_control == 1 ]]; then
    cat "$work/output"
    printf 'required-parents.test: %s: observed status %s\n' "$name" "$status"
  fi
  if [[ $want == pass && $status != 0 || $want == refuse && $status == 0 || $want != pass && $want != refuse && $status != "$want" ]]; then
    cat "$work/output" >&2
    printf 'required-parents.test: %s: status %s, want %s\n' "$name" "$status" "$want" >&2
    exit 1
  fi
  printf 'required-parents.test: %s: %s\n' "$name" "$want"
}

if [[ $red_control == 1 ]]; then
  export REQUIRED_PARENTS_FIXTURE_LEGACY=1
  expect_status pass legacy-complete "$complete" -test.paniconexit0 -test.run="$pattern"
  expect_status refuse missing-parent "$first"$'\nPASS' -test.paniconexit0 -test.run="$pattern"
  exit 0
fi

expect_status pass complete "$complete" -test.paniconexit0 -test.run="$pattern"
expect_status pass reordered "$complete" -test.paniconexit0 --test.run '^(TestSecond|TestFirst)$' -test.timeout=30s
expect_status pass unrelated-values "$complete" -test.paniconexit0 -test.timeout 30s -test.run="$pattern" -test.count 1
if [[ -n $generated_check ]]; then
  REQUIRED_PARENTS_FIXTURE_USE_GENERATED=1 expect_status pass generated-launcher "$complete" -test.paniconexit0 -test.run="$pattern"
  REQUIRED_PARENTS_FIXTURE_USE_GENERATED=1 expect_status refuse generated-missing-parent "$first"$'\nPASS' -test.run="$pattern"
fi
parallel=$'=== RUN   TestFirst\n=== PAUSE TestFirst\n=== RUN   TestSecond\n--- PASS: TestSecond (0.00s)\n=== CONT  TestFirst\n=== RUN   TestFirst/child\n--- PASS: TestFirst (0.00s)\n    --- PASS: TestFirst/child (0.00s)\nPASS'
expect_status pass parallel-descendant "$parallel" -test.run "$pattern"
expect_status pass slash-descendant $'=== RUN   TestFirst\n=== RUN   TestFirst/group/child\n--- PASS: TestFirst (0.00s)\n    --- PASS: TestFirst/group/child (0.00s)\n'"$second"$'\nPASS' -test.run="$pattern"
append=TestAnAppendWaitsAtMostOneFillBatchWithThePairStored
printf '["TestFirst","%s"]\n' "$append" >"$work/parents.json"
expect_status pass append-opt-in-skip "$first"$'\n=== RUN   '"$append"$'\n--- SKIP: '"$append"$' (0.00s)\nPASS' "-test.run=^(TestFirst|$append)$"
printf '%s\n' '["TestFirst","TestSecond"]' >"$work/parents.json"
expect_status refuse missing-parent "$first"$'\nPASS' -test.run="$pattern"
expect_status refuse parent-skip "$first"$'\n=== RUN   TestSecond\n--- SKIP: TestSecond (0.00s)\nPASS' -test.run="$pattern"
expect_status refuse parent-failure "$first"$'\n=== RUN   TestSecond\n--- FAIL: TestSecond (0.00s)\nFAIL' -test.run="$pattern"
for terminal in SKIP FAIL; do
  expect_status refuse "descendant-$terminal" $'=== RUN   TestFirst\n=== RUN   TestFirst/child\n--- PASS: TestFirst (0.00s)\n    --- '"$terminal"$': TestFirst/child (0.00s)\n'"$second"$'\nPASS' -test.run="$pattern"
done
expect_status refuse unfinished-descendant $'=== RUN   TestFirst\n=== RUN   TestFirst/child\n--- PASS: TestFirst (0.00s)\n'"$second"$'\nPASS' -test.run="$pattern"
expect_status refuse duplicate-parent-run "$first"$'\n'"$first"$'\n'"$second"$'\nPASS' -test.count=2 -test.run="$pattern"
expect_status refuse duplicate-parent-terminal "$first"$'\n--- PASS: TestFirst (0.00s)\n'"$second"$'\nPASS' -test.run="$pattern"
expect_status refuse duplicate-descendant-run $'=== RUN   TestFirst\n=== RUN   TestFirst/child\n=== RUN   TestFirst/child\n--- PASS: TestFirst (0.00s)\n    --- PASS: TestFirst/child (0.00s)\n'"$second"$'\nPASS' -test.run="$pattern"
expect_status refuse duplicate-descendant-terminal $'=== RUN   TestFirst\n=== RUN   TestFirst/child\n--- PASS: TestFirst (0.00s)\n    --- PASS: TestFirst/child (0.00s)\n    --- PASS: TestFirst/child (0.00s)\n'"$second"$'\nPASS' -test.run="$pattern"
expect_status refuse terminal-without-run $'--- PASS: TestFirst (0.00s)\n'"$second"$'\nPASS' -test.run="$pattern"
expect_status refuse unexpected-parent "$first"$'\n'"$second"$'\n=== RUN   TestOther\n--- PASS: TestOther (0.00s)\nPASS' -test.run="$pattern"
expect_status refuse malformed-parent "$first"$'\n'"$second"$'\n=== RUN   TestOther/child\nPASS' -test.run="$pattern"
expect_status refuse malformed-test-name "$first"$'\n'"$second"$'\n=== RUN   TestFirst malformed\nPASS' -test.run="$pattern"
expect_status refuse malformed-pause $'=== PAUSE TestFirst\n'"$complete" -test.run="$pattern"
expect_status refuse descendant-without-ancestor $'=== RUN   TestFirst/child\n'"$complete" -test.run="$pattern"
expect_status refuse missing-package-terminal "$first"$'\n'"$second" -test.run="$pattern"
expect_status refuse package-failure "$first"$'\n'"$second"$'\nFAIL' -test.run="$pattern"
expect_status refuse positional-selection "$complete" positional -test.run="$pattern"
expect_status refuse selection-after-terminator "$complete" -- -test.run="$pattern"
expect_status refuse empty-evidence PASS -test.run="$pattern"
expect_status refuse missing-selection "$complete"
expect_status refuse empty-selection "$complete" -test.run=
expect_status refuse narrowed-selection "$complete" '-test.run=^(TestFirst)$'
expect_status refuse undeclared-selection "$complete" '-test.run=^(TestFirst|TestOther)$'
expect_status refuse descendant-selection "$complete" '-test.run=^(TestFirst|TestSecond)$/child'
expect_status refuse duplicate-selection "$complete" -test.run="$pattern" --test.run="$pattern"
expect_status refuse missing-run-value "$complete" -test.run
for flag in -test.skip --test.skip; do
  expect_status refuse "${flag#-}-separate" "$complete" -test.run="$pattern" "$flag" '^TestFirst$'
  expect_status refuse "${flag#-}-equals" "$complete" -test.run="$pattern" "$flag="
done
TESTBRIDGE_TEST_ONLY='-^TestOther$' expect_status refuse testbridge-exclusion "$complete" -test.run="$pattern"
TESTBRIDGE_TEST_ONLY='^TestFirst$' expect_status refuse testbridge-selection "$complete" -test.run="$pattern"
printf '%s\n' "$complete" >"$work/input.log"
status=0
GO_TEST_WRAP_TESTV=0 "$work/check" "$work/input.log" -test.run="$pattern" >"$work/output" 2>&1 || status=$?
[[ $status != 0 ]] || { echo 'required-parents.test: unjudged output passed' >&2; exit 1; }
printf 'required-parents.test: unjudged: refuse\n'
for declaration in '[]' '["TestFirst","TestFirst"]' '["TestFirst/child"]' '["TestMain"]' '{}' 'null'; do
  printf '%s\n' "$declaration" >"$work/parents.json"
  expect_status refuse invalid-declaration "$complete" -test.run="$pattern"
done
printf '%s\n' '["TestFirst","TestSecond"]' >"$work/parents.json"
REQUIRED_PARENTS_FIXTURE_STATUS=7 expect_status 7 process-tail "$complete" -test.run="$pattern"
REQUIRED_PARENTS_FIXTURE_CAP=missing expect_status refuse missing-cap-record "$complete" -test.run="$pattern"
REQUIRED_PARENTS_FIXTURE_CAP=over expect_status refuse over-cap "$complete" -test.run="$pattern"
export REQUIRED_PARENTS_FIXTURE_LEGACY=1
expect_status pass legacy-call "$complete" -test.run="$pattern"
GO_TEST_WRAP_TESTV=0 "$work/check" "$work/input.log" -test.run="$pattern"
printf 'required-parents.test: legacy-unjudged: pass\n'
