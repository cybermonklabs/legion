#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export RESULTS_MANY_HEADS_CELLS='c9*'
exec bash "$root/scripts/e2e/results-many-heads.sh"
