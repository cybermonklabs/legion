#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy vet ./internal/cipher/logindb; go -C packages/envoy test -race -count=2 ./internal/cipher/logindb 2>&1 | tail -30; echo "=== logindb rc=${PIPESTATUS[0]}"
packages/envoy/scripts/airlock-mutants.sh nats-session-path-hold-rollback-without-an-end nats-session-path-rollback-without-an-end nats-session-path-login-key-read-without-an-end
