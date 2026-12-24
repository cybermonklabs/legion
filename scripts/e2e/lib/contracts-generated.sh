#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
(cd "$root" && bun packages/contracts/scripts/gen-api.ts) >&2
exec "$@"
