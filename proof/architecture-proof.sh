#!/usr/bin/env bash
set -euo pipefail
out=${1:?usage: architecture-proof.sh <absolute evidence directory>}
root=${RT_ROOT:-$PWD}
mkdir -p "$out"
export TMPDIR="$out/tmp" GOMAXPROCS=4
mkdir -p "$TMPDIR"
cd "$root/packages/envoy"
go run ./cmd/dispatch-modules build-golangci-lint "$out/golangci-lint" 2>&1 | tee "$out/build.log"
go run ./cmd/dispatch-modules lint --exact --golangci-lint "$out/golangci-lint" 2>&1 | tee "$out/lint.log"
go run ./cmd/dispatch-modules prove --golangci-lint "$out/golangci-lint" 2>&1 | tee "$out/prove.log"
go run ./cmd/architecture-check ../../.dispatch/architecture 2>&1 | tee "$out/architecture.log"
