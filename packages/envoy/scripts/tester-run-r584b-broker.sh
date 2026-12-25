#!/usr/bin/env bash
# INFRA-8446 tester's run wrapper for control arm counted-r584b-broker-head: runs the command below from packages/envoy.
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1
exec go test -race -count=1 -v -timeout 3m -run '^TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace$' ./cmd/listener
