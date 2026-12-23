#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/lib/hnsw-freeze.sh" scenarios "$@"
