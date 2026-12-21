#!/bin/bash
set -euo pipefail
[ "${1:-}" = --target ] || exit 1
shard=$2
stack=$3
shift 3
if [ "$stack" = stub ]; then
  shift 2
fi
shard_args=(--shard=1/1)
if [ "${1:-}" = --split ]; then
  shard_args=("--shard=$2")
  shift 2
fi
[ "${1:-}" = -- ] || exit 1
shift
bunx playwright test --config e2e/playwright.config.ts --project="p$shard" "${shard_args[@]}" "$@"
