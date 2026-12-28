#!/usr/bin/env bash
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
go -C packages/envoy vet ./internal/bus ./natslayout/... ; echo "=== vet rc=$?"
go -C packages/envoy test -count=1 -timeout 30m ./internal/bus ./natsgrant ./natslayout/... ./natscensus ./consumernames ./infra/barrierread ./infra/core 2>&1; echo "=== go rc=$?"
