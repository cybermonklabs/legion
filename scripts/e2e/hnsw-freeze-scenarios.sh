#!/usr/bin/env bash
# cf-scenarios: actual servers, seven PostgreSQL cases and seven actual wrong builds.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/lib/hnsw-freeze.sh" scenarios "$@"
