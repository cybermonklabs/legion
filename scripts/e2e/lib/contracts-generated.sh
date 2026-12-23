#!/usr/bin/env bash
# Render both OpenAPI documents from this tree before running a Bun test. The red-at-base
# harness copies this wrapper and its test files into the base's worktree, so build that
# worktree's Go routes, not the caller's files. Run the test in the original directory.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
generated=$root/packages/contracts/generated
for version in 1 2; do
  output=$generated/dispatch-api-v$version/openapi.json
  mkdir -p "$(dirname "$output")"
  GOWORK="$root/go.work" GOFLAGS= go -C "$root/packages/envoy" run ./cmd/dispatch openapi --version "$version" --out "$output" >&2
  if [[ ! -s $output ]]; then
    printf 'contracts-generated.sh: Dispatch wrote no OpenAPI document to %s\n' "$output" >&2
    exit 1
  fi
done
exec "$@"
