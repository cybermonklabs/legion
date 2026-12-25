#!/usr/bin/env bash
# cf-rebuild: the index upkeep's seventeen cases against actual servers, after the mutation controls of
# their judgements.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/lib/index-upkeep.sh" rebuild "$@"
