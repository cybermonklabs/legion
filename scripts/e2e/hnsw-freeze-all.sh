#!/usr/bin/env bash
# cf-freeze-all: actual servers, three PostgreSQL cases and four actual wrong builds.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/lib/hnsw-freeze.sh" freeze-all "$@"
