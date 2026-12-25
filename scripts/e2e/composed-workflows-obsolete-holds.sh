#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
exec bash "$root/scripts/e2e/composed-workflows.sh" "$@" --cases obsolete-holds \
  --holds-pins "$root/scripts/e2e/composed-workflows-obsolete-holds-pins.json"
