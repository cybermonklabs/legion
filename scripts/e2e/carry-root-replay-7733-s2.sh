#!/usr/bin/env bash
# Prove fresh Go build, vet and package-coverage parity for sub-batch 7733-s2 of the fixed replay cohort, run only after batch 7733 overran.
# This entry is dispatch-only because its checkout's tools tree must have a published fixture.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
exec python3 "$root/scripts/e2e/lib/carry-root-replay.py" 7733-s2
