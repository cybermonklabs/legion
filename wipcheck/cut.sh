#!/usr/bin/env bash
# the test of a cut migration, which compares with an uncut one, and its planted fault
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy test -count=3 ./internal/cipher/logindb; echo "=== logindb rc=$?"
packages/envoy/scripts/airlock-mutants.sh nats-session-path-login-migration-outlives-its-time nats-session-path-rollback-without-an-end
