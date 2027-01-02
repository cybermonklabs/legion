#!/bin/bash
# runbin.sh <log> <binary> <pkg dir> <pattern> [flags]
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
log=/legion/scratch/tmp/talks/$1.log; bin=/legion/scratch/tmp/talks/bin/$2
cd /legion/workspaces/cybermonklabs/legion/infra-10516.talks/packages/envoy/internal/dispatch/$3 || exit 9; pat=$4; shift 4
$bin -test.run "$pat" -test.timeout 9m "$@" > $log 2>&1; rc=$?
grep -vE ' (INFO|WARN|ERROR) |^\s*$|^\s+(GET|PUT|POST|PATCH|DELETE) /api' $log | cut -c1-1500 | tail -n 120
echo "exit $rc"
