#!/usr/bin/env bash
# Land a merge of the base in reviewing, after the review App's approval and while the approved
# head's required check still runs: conflict-accepting.sh --landing reviewing, with the same inputs
# and controls, carry-ignores-checks among them. The approval stands at the merge, and the round
# ends only once the merge's own required check passed.
# CONFLICT_REVIEWING_EVIDENCE_DIR keeps this proof's transcript and daemon log.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
exec bash "$root/scripts/e2e/conflict-accepting.sh" --landing reviewing "$@"
