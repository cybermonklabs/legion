#!/bin/bash
# run.sh <log> <pkg> <pattern> [more go test flags]
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
log=/legion/scratch/tmp/talks/$1.log; pkg=$2; pat=$3; shift 3
go test -tags testhooks -count=1 "$@" "$pkg" -run "$pat" > $log 2>&1; rc=$?
grep -vE ' (INFO|WARN|ERROR) |^\s*$|^\s+(GET|PUT|POST|PATCH|DELETE) /api' $log | cut -c1-1500 | tail -n 120
echo "exit $rc"
