#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

entrypoint=${1:?usage: go-test-checks.test.sh database_skips_check|backend_count_check}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
runfiles="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main"
mkdir -p "$work/poison"
cat >"$work/poison/jq" <<'STUB'
#!/bin/sh
echo 'the jq of the incoming PATH ran' >&2
exit 97
STUB
chmod +x "$work/poison/jq"
unset GO_TEST_SHARD_TESTS GO_TEST_DECLARED_TESTS LEGION_GO_SHARD_FILTER
target=//packages/envoy/internal/checkfixture:fixture_test

run_check() {
  local log=$1
  shift
  status=0
  (
    cd "$runfiles"
    PATH="$work/poison:$PATH" GO_TEST_WRAP_TESTV=1 TEST_TARGET=$target \
      "packages/envoy/scripts/$entrypoint" "$log" "$@"
  ) >"$work/stdout" 2>"$work/stderr" || status=$?
  out=$(cat "$work/stdout")
  err=$(cat "$work/stderr")
  printf '%s\n' "$out"
  cat "$work/stderr" >&2
}

database_skips_cases() {
  local append=TestTheStoredPairTriggerKeepsEachAppendAndPrintsItsCost
  printf '\026%s\n' \
    '=== RUN   TestReadsTheStore' \
    '--- PASS: TestReadsTheStore (0.00s)' \
    'PASS' >"$work/passed.log"
  printf '\026%s\n' \
    '=== RUN   TestReadsTheStore' \
    '--- PASS: TestReadsTheStore (0.00s)' \
    '=== RUN   TestNeedsTheDatabase' \
    '--- SKIP: TestNeedsTheDatabase (0.00s)' \
    'PASS' >"$work/skipped.log"
  printf '\026%s\n' \
    '=== RUN   TestReadsTheStore' \
    '--- PASS: TestReadsTheStore (0.00s)' \
    "=== RUN   $append" \
    "--- SKIP: $append (0.00s)" \
    'PASS' >"$work/shard.log"

  echo 'case: the database-skip check passes a converted log with no skip'
  run_check "$work/passed.log"
  check 'exits 0' "$(is "$status" 0)"
  check 'counts no skip' "$(contains "$out" '^database_skips=0$')"
  check 'names no skipped test' "$(is "$(contains "$out" '^SKIP ')" false)"

  echo 'case: the database-skip check counts a converted log skip'
  run_check "$work/skipped.log"
  check 'exits 1' "$(is "$status" 1)"
  check 'names the skipped test of the target package' \
    "$(contains "$out" '^SKIP github.com/sjawhar/envoy/internal/checkfixture TestNeedsTheDatabase$')"
  check 'counts one skip, not an unreadable report' "$(contains "$out" '^database_skips=1$')"

  target=//packages/envoy/internal/dispatch/api:api_test
  echo "case: the database-skip check holds a filtered shard to the expected skips of the tests it ran"
  export LEGION_GO_SHARD_FILTER="TestReadsTheStore|$append"
  run_check "$work/shard.log"
  unset LEGION_GO_SHARD_FILTER
  check 'exits 0' "$(is "$status" 0)"
  check 'counts no skip' "$(contains "$out" '^database_skips=0$')"
  check 'names no skipped test' "$(is "$(contains "$out" '^SKIP ')" false)"

  echo "case: without a shard filter, the database-skip check holds the same log to every expected skip of its package"
  run_check "$work/shard.log"
  check 'exits 1' "$(is "$status" 1)"
  check 'reads the report as unknown' "$(contains "$out" '^database_skips=UNKNOWN$')"
  check 'names the expected skips of tests the log does not hold' \
    "$(contains "$err" 'EXPECTED_SKIPS names github.com/sjawhar/envoy/internal/dispatch/api Test.*, which the report .* does not hold')"
}

backend_count_cases() {
  mkdir -p "$work/registry"
  touch "$work/registry/alpha.go" "$work/registry/beta.go"
  export BACKEND_COUNT_REGISTRY="$work/registry"
  printf '\026%s\n' \
    '=== RUN   TestStoreForms' \
    '=== RUN   TestStoreForms/alpha' \
    '=== NAME  TestStoreForms' \
    '=== RUN   TestStoreForms/beta' \
    '=== NAME  TestStoreForms' \
    '--- PASS: TestStoreForms (0.00s)' \
    '    --- PASS: TestStoreForms/alpha (0.00s)' \
    '    --- PASS: TestStoreForms/beta (0.00s)' \
    '=== NAME' \
    '=== RUN   TestOpenForms' \
    '=== RUN   TestOpenForms/alpha' \
    '=== NAME  TestOpenForms' \
    '=== RUN   TestOpenForms/beta' \
    '=== NAME  TestOpenForms' \
    '--- PASS: TestOpenForms (0.00s)' \
    '    --- PASS: TestOpenForms/alpha (0.00s)' \
    '    --- SKIP: TestOpenForms/beta (0.00s)' \
    '=== NAME' \
    'PASS' >"$work/backends.log"

  echo 'case: the backend-count check counts converted store subtests'
  run_check "$work/backends.log" '-test.run=^(TestStoreForms|TestOpenForms)$'
  check 'exits 1 for the store without a passing subtest' "$(is "$status" 1)"
  check 'counts each passing store subtest' "$(contains "$out" '^TestStoreForms alpha=1 beta=1$')"
  check 'does not count a skipped store subtest as a pass' "$(contains "$out" '^TestOpenForms alpha=1 beta=0$')"
}

case $entrypoint in
  database_skips_check) database_skips_cases ;;
  backend_count_check) backend_count_cases ;;
  *)
    echo "go-test-checks.test.sh: $entrypoint is neither database_skips_check nor backend_count_check" >&2
    exit 2
    ;;
esac

summary "$entrypoint judges converted reports with its declared jq"
