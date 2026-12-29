#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy test -race -count=3 ./internal/cipher/logindb 2>&1 | tail -30; echo "=== logindb rc=${PIPESTATUS[0]}"
packages/envoy/scripts/airlock-mutants.sh nats-session-path-login-pool-keeps-a-silent-place nats-session-path-login-tables-keep-a-silent-place nats-session-path-login-silent-connection-keeps-its-place
