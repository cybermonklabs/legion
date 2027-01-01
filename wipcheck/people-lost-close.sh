#!/usr/bin/env bash
# people-lost-close.sh: the close by a token that lost its last project, and the closes of the same route, plain
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy || exit 2
go test -tags testhooks -count=1 -timeout 20m -v -run 'LostItsLastProject' ./internal/dispatch/api/tests/access 2>&1 | grep -E '^ *--- |^(ok|FAIL|panic|#)|\.go:[0-9]+:' | grep -v 'cloned from' | cut -c1-900
a=${PIPESTATUS[0]}
go test -tags testhooks -count=1 -timeout 20m -v -run 'Close' ./internal/dispatch/api/tests/issues 2>&1 | grep -E '^(--- |ok|FAIL|panic|#)|^ +--- FAIL|\.go:[0-9]+:' | grep -v 'cloned from' | cut -c1-600
b=${PIPESTATUS[0]}
echo "=== close rc=$a issues rc=$b"; [ "$a$b" = 00 ]
