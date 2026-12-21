#!/usr/bin/env bash
# Prove fresh Go build, vet and package-coverage parity for batch 7820 of the fixed replay cohort.
# This entry is dispatch-only because its checkout's tools tree must have a published fixture.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
exec python3 "$root/scripts/e2e/lib/carry-root-replay.py" 7820
