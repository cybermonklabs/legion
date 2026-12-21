#!/usr/bin/env bash
# reset-test.sh: the head-side tests of the harness in a test pod at this commit, with the tested head at
# RT_SECOND_ROOT (legion-remote-test.sh --second-ref <head> --sh 'bash packages/envoy/loadtest/cshaped/reset-test.sh').
# The tests join a copy of the head's refs package, so the pod's checkout of the head stays as fetched.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
: "${RT_SECOND_ROOT:?run with --second-ref <the tested head>}"
head=$(mktemp -d)
cp -r "$RT_SECOND_ROOT/." "$head/"
cp "$here/reset_test.go.txt" "$head/packages/envoy/internal/dispatch/refs/zz_cshaped_reset_test.go"
cp "$here/readers_sql_test.go.txt" "$head/packages/envoy/internal/dispatch/refs/zz_cshaped_readers_sql_test.go"
echo "reset-test: head $(git -C "$head" rev-parse HEAD), reset.sql sha256 $(sha256sum "$here/reset.sql" | cut -d' ' -f1)"
cd "$head/packages/envoy"
CSHAPED_SQL_DIR=$here go test ./internal/dispatch/refs -run '^(TestCshapedResetMakesACutoverState|TestCshapedStoredStartReadersAndDay)$' -count=1 -v -timeout 30m
