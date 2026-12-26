#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export RESULTS_MANY_HEADS_CELLS='c9a*,c9b*,c9c*,c9d*,c9e*,c9f*,c9g*,c9h*,c9i*,c9j*,c9k*,c9l*,c9m*,c9n*,c9o*,c9q*,c7179-cold-long-history-miss'
exec bash "$root/scripts/e2e/results-many-heads.sh"
