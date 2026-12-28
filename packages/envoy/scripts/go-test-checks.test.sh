#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
runfiles="${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main"
mkdir -p "$work/poison" "$work/registry"
cat >"$work/poison/jq" <<'STUB'
#!/bin/sh
echo 'the jq of the incoming PATH ran' >&2
exit 97
STUB
chmod +x "$work/poison/jq"
touch "$work/registry/alpha.go" "$work/registry/beta.go"
export BACKEND_COUNT_REGISTRY="$work/registry"
unset GO_TEST_SHARD_TESTS GO_TEST_DECLARED_TESTS LEGION_GO_SHARD_FILTER

run_check() {
  local entrypoint=$1 log=$2
  shift 2
  status=0
  (
    cd "$runfiles"
    PATH="$work/poison:$PATH" GO_TEST_WRAP_TESTV=1 TEST_TARGET=//packages/envoy/internal/checkfixture:fixture_test \
      "packages/envoy/scripts/$entrypoint" "$log" "$@"
  ) >"$work/stdout" 2>"$work/stderr" || status=$?
  out=$(cat "$work/stdout")
  printf '%s\n' "$out"
  cat "$work/stderr" >&2
}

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

echo 'case: the database-skip check passes a converted log with no skip'
run_check database_skips_check "$work/passed.log"
check 'exits 0' "$(is "$status" 0)"
check 'counts no skip' "$(contains "$out" '^database_skips=0$')"
check 'names no skipped test' "$(is "$(contains "$out" '^SKIP ')" false)"

echo 'case: the database-skip check counts a converted log skip'
run_check database_skips_check "$work/skipped.log"
check 'exits 1' "$(is "$status" 1)"
check 'names the skipped test of the target package' \
  "$(contains "$out" '^SKIP github.com/sjawhar/envoy/internal/checkfixture TestNeedsTheDatabase$')"
check 'counts one skip, not an unreadable report' "$(contains "$out" '^database_skips=1$')"

echo "case: the database-skip check selects a filtered shard's tests before it counts"
export LEGION_GO_SHARD_FILTER=1
run_check database_skips_check "$work/skipped.log"
unset LEGION_GO_SHARD_FILTER
check 'exits 1' "$(is "$status" 1)"
check 'names the skipped test of the target package' \
  "$(contains "$out" '^SKIP github.com/sjawhar/envoy/internal/checkfixture TestNeedsTheDatabase$')"
check 'counts one skip, not an unreadable report' "$(contains "$out" '^database_skips=1$')"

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
run_check backend_count_check "$work/backends.log" '-test.run=^(TestStoreForms|TestOpenForms)$'
check 'exits 1 for the store without a passing subtest' "$(is "$status" 1)"
check 'counts each passing store subtest' "$(contains "$out" '^TestStoreForms alpha=1 beta=1$')"
check 'does not count a skipped store subtest as a pass' "$(contains "$out" '^TestOpenForms alpha=1 beta=0$')"

summary 'the Go test checks judge converted reports with their declared jq'
