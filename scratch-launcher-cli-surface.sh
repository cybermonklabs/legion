#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
scratch=$(mktemp -d "$RUNNER_TEMP/launcher-cli-surface.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
go -C packages/daemon build -o "$scratch/legion" ./cmd/legion
LEGION_SMOKE_BINARY="$scratch/legion" python3 scratch-launcher-cli-smoke.py
