#!/usr/bin/env bash
# Read a private evidence bundle containing the hosted run's resolved Legion revision,
# both GitHub merge receipts, and the absolute local repositories holding the three trees.
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
exec bun "$root/scripts/e2e/lib/answer-rollout-audit.ts" retirement "$@"
