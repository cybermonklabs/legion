#!/usr/bin/env bash
# Land a merge of the base in retro, after the review App's approval and the architect's sign-off:
# conflict-accepting.sh --landing retro, with the same inputs and controls. The daemon asks no new
# review, and the merger merges the merge once its required check passed.
# CONFLICT_RETRO_EVIDENCE_DIR keeps this proof's transcript and daemon log.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/conflict-accepting.sh" --landing retro "$@"
