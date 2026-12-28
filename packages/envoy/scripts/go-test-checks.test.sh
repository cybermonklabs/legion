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
printf '#!/usr/bin/env bash\ntouch %q\necho "the jq of the incoming PATH ran" >&2\nexit 97\n' "$work/poison/ran" >"$work/poison/jq"
chmod +x "$work/poison/jq"
unset GO_TEST_SHARD_TESTS GO_TEST_DECLARED_TESTS LEGION_GO_SHARD_FILTER
fixture=//packages/envoy/internal/checkfixture:fixture_test

run_check() {
  local target=$1 log=$2
  shift 2
  status=0
  PATH="$work/poison:$PATH" GO_TEST_WRAP_TESTV=1 TEST_TARGET=$target \
    "$runfiles/packages/envoy/scripts/$entrypoint" "$log" "$@" >"$work/stdout" 2>"$work/stderr" || status=$?
  out=$(cat "$work/stdout")
  err=$(cat "$work/stderr")
  printf '%s\n' "$out"
  cat "$work/stderr" >&2
}

runfiles_without() {
  local srcdir=$1 file=$2
  mkdir -p "$srcdir/_main"
  cp -RL "$runfiles/." "$srcdir/_main/"
  rm "$srcdir/_main/$file"
}

refusal_case() {
  local srcdir=$work/no-pinned-jq
  runfiles_without "$srcdir" packages/envoy/scripts/pinned-jq/jq
  echo "case: $entrypoint refuses runfiles that hold no pinned jq"
  TEST_SRCDIR=$srcdir run_check "$fixture" "$@"
  check 'exits 2' "$(is "$status" 2)"
  check 'names the missing pinned jq' "$(contains "$err" "no jq at $srcdir/_main/packages/envoy/scripts/pinned-jq/jq:")"
  check 'runs no jq of the incoming PATH' "$([[ -e $work/poison/ran ]] && echo false || echo true)"
}

database_skips_cases() {
  local skips=packages/envoy/scripts/database-skips.sh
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
    '=== RUN   TestSkipsInTheShard' \
    '--- SKIP: TestSkipsInTheShard (0.00s)' \
    'PASS' >"$work/shard.log"
  printf '%s\n' \
    '["github.com/sjawhar/envoy/internal/checkfixture", "TestSkipsInTheShard", "is a skip of a test the shard runs"]' \
    '["github.com/sjawhar/envoy/internal/checkfixture", "TestSkipsOutsideTheShard", "is a skip of a test only another shard runs"]' \
    >"$work/expected-skips"
  runfiles_without "$work/own-skips" "$skips"
  printf '#!/usr/bin/env bash\nexec %q --expected-skips %q "$@"\n' "$runfiles/$skips" "$work/expected-skips" >"$work/own-skips/_main/$skips"
  chmod +x "$work/own-skips/_main/$skips"

  echo 'case: the database-skip check passes a converted log with no skip'
  run_check "$fixture" "$work/passed.log"
  check 'exits 0' "$(is "$status" 0)"
  check 'counts no skip' "$(contains "$out" '^database_skips=0$')"
  check 'names no skipped test' "$(is "$(contains "$out" '^SKIP ')" false)"

  echo 'case: the database-skip check counts a converted log skip'
  run_check "$fixture" "$work/skipped.log"
  check 'exits 1' "$(is "$status" 1)"
  check 'names the skipped test of the target package' \
    "$(contains "$out" '^SKIP github.com/sjawhar/envoy/internal/checkfixture TestNeedsTheDatabase$')"
  check 'counts one skip, not an unreadable report' "$(contains "$out" '^database_skips=1$')"

  echo "case: the database-skip check holds a filtered shard to the expected skips of the tests it ran"
  TEST_SRCDIR=$work/own-skips LEGION_GO_SHARD_FILTER='TestReadsTheStore|TestSkipsInTheShard' \
    run_check "$fixture" "$work/shard.log"
  check 'exits 0' "$(is "$status" 0)"
  check 'counts no skip' "$(contains "$out" '^database_skips=0$')"
  check 'names no skipped test' "$(is "$(contains "$out" '^SKIP ')" false)"

  echo "case: without a shard filter, the database-skip check holds the same log to every expected skip of its package"
  TEST_SRCDIR=$work/own-skips run_check "$fixture" "$work/shard.log"
  check 'exits 1' "$(is "$status" 1)"
  check 'reads the report as unknown' "$(contains "$out" '^database_skips=UNKNOWN$')"
  check 'names the expected skip of a test the log does not hold' \
    "$(contains "$err" 'EXPECTED_SKIPS names github.com/sjawhar/envoy/internal/checkfixture TestSkipsOutsideTheShard, which the report .* does not hold')"

  refusal_case "$work/passed.log"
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
  run_check "$fixture" "$work/backends.log" '-test.run=^(TestStoreForms|TestOpenForms)$'
  check 'exits 1 for the store without a passing subtest' "$(is "$status" 1)"
  check 'counts each passing store subtest' "$(contains "$out" '^TestStoreForms alpha=1 beta=1$')"
  check 'does not count a skipped store subtest as a pass' "$(contains "$out" '^TestOpenForms alpha=1 beta=0$')"

  refusal_case "$work/backends.log" '-test.run=^(TestStoreForms|TestOpenForms)$'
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
