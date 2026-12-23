#!/usr/bin/env bash
# Dispatch-only proof on the candidate branch. The explicit predecessor commits and migration
# version are read from a data file in that branch. The shared driver owns services and evidence.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
exec bash "$root/scripts/e2e/composed-workflows.sh" "$@" --cases obsolete-holds \
  --holds-pins "$root/scripts/e2e/composed-workflows-obsolete-holds-pins.json"
