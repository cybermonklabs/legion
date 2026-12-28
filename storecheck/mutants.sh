#!/usr/bin/env bash
# the logindb tests with both builds, then each planted fault that they have to see
here=$(cd "$(dirname "$0")" && pwd); cd "$here/../packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
for tags in "" testhooks; do go test -tags "$tags" -count=1 -v -timeout 80s ./internal/cipher/logindb 2>&1 | grep -v '^time='; echo "=== logindb '$tags' rc=${PIPESTATUS[0]}"; done
go test -count=1 ./internal/cipher/natshold ./internal/cipher/sessionpath ./internal/cipher/store/storetest ./internal/cipher/natscallout; echo "=== neighbours rc=$?"
names=$(cd internal/cipher/sessionpath/testdata/mutants && ls nats-session-path-login-{schema,migration,refusal-not,read-outlives,hold}* nats-session-path-rollback-* nats-session-path-hold-rollback-*)
scripts/airlock-mutants.sh $names 2>&1; echo "=== mutants rc=$?"
