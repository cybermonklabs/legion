#!/usr/bin/env bash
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
