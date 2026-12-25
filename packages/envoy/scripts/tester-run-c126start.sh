#!/usr/bin/env bash
# INFRA-8446 tester's run wrapper for control arm counted-c126start-head: runs the command below from packages/envoy.
set -euo pipefail
cd "$(dirname "$0")/.."
export CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1
exec bash scripts/forced-order.sh -tests TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream/no_duplicate_window ./cmd/listener
