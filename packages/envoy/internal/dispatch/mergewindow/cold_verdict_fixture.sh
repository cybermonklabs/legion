#!/usr/bin/env bash
set -euo pipefail

root=${RUNFILES_DIR:-${TEST_SRCDIR:-$0.runfiles}}
root=$(cd -- "$root" && pwd)
tools=$root/cold-verdict-fixture
if [[ $1 == clock ]]; then
  exec "$tools/clock" clock
fi

if [[ -n ${PG_SNAPSHOT_VERIFY_DUMP:-} ]]; then
  mode=("MERGEWINDOW_COLD_VERDICT_PG_DUMP=$PG_SNAPSHOT_VERIFY_DUMP"
        "DISPATCH_TEST_DATABASE_URL=postgres://postgres@localhost/postgres?host=$1&port=5432&sslmode=disable"
        "DISPATCH_TEST_BAZEL_TEMPLATE=1")
else
  mode=("MERGEWINDOW_COLD_VERDICT_BUILD_SOCKET=$1")
fi
test_log="$1/cold-verdict-fixture.log"
env TEST_SRCDIR="$root" TEST_WORKSPACE=_main TMPDIR="$1" PATH="$tools:$PATH" "${mode[@]}" \
  "$tools/test" -test.v -test.run '^TestMergeWindowVerdictForEveryPullRequest$/^cold_700_without_statistics$' -test.timeout=8m | tee "$test_log"
if ! grep -Fq -- '--- PASS: TestMergeWindowVerdictForEveryPullRequest/cold_700_without_statistics ' "$test_log"; then
  echo "cold verdict fixture: the cold 700 subtest did not complete" >&2
  exit 1
fi
