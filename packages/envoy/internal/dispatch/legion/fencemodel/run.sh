#!/usr/bin/env bash
set -euo pipefail

usage='usage: run.sh <runfiles path of the unpatched replay binary> <model command>...'
binary=${TEST_SRCDIR:?}/${1:?$usage}
shift
: "${1:?$usage}" "${DISPATCH_TEST_DATABASE_URL:?run.sh: the target supplies PostgreSQL}"

(
  cd "$(dirname "${BASH_SOURCE[0]}")"
  export GO_TEST_WRAP=0
  unset GO_TEST_RUN_FROM_BAZEL TESTBRIDGE_TEST_ONLY TESTBRIDGE_TEST_RUNNER_FAIL_FAST TEST_TOTAL_SHARDS
  expected=$'TestReplayRaiseSetupFailures\nTestReplayRaiseControl'
  pattern="^(${expected//$'\n'/|})\$"
  listed=$("$binary" -test.list "$pattern")
  if [[ $listed != "$expected" ]]; then
    printf 'run.sh: %s lists other setup regressions than the two it must run:\n%s\n' "$binary" "$listed" >&2
    exit 1
  fi
  "$binary" -test.v -test.count=1 -test.paniconexit0 -test.run "$pattern"
)
exec "$@"
