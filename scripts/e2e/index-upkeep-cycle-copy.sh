#!/usr/bin/env bash
# cf-cycle-copy: the server's own rebuild-and-cleanup cycle on a production-shaped copy of embeddings
# under production's write rate, within the cycle limit.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/lib/index-upkeep.sh" cycle-copy "$@"
