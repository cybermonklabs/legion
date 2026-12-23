#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
archive=$(umask 0002 && bash ../../scripts/e2e/lib/pack-plugin.sh pi-envoy "$work")
PI_ENVOY_PACK_ARCHIVE="$archive" bun test --timeout 50000 --path-ignore-patterns 'extensions/*-omp.test.ts' "$@"
