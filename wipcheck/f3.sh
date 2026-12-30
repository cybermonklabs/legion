#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
packages/envoy/scripts/airlock-mutants.sh nats-callout-reads-a-caller-that-left nats-callout-reads-only-errors-of-the-database nats-session-path-login-pool-keeps-an-ended-connection
