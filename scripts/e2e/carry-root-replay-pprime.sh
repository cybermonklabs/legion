#!/usr/bin/env bash
# Prove a clean fresh Go build and vet and full package coverage for batch pprime of the fixed replay cohort, the moves applied to P' alone.
# This entry is dispatch-only because its checkout's tools tree must have a published fixture.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
exec python3 "$root/scripts/e2e/lib/carry-root-replay.py" pprime
