#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
exec bash "$root/scripts/e2e/single-node-acceptance.sh" --scenario architect-a2-e3 "$@"
