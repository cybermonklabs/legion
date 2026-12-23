#!/usr/bin/env bash
set -euo pipefail

base=${1:-}
if [[ -z $base ]]; then
  echo "squawk-migrations-check.sh: no base commit; usage: squawk-migrations-check.sh <base>" >&2
  exit 2
fi
root=$(git rev-parse --show-toplevel)
cd "$root"
image=ghcr.io/sbdchd/squawk@sha256:5c1fddeee26b652888ab773080539962ee39376a40b427be50109d973d167261
BASE=$base SQUAWK="docker run --rm --network none -v $root:/data:ro $image" exec packages/envoy/scripts/squawk-migrations.sh
