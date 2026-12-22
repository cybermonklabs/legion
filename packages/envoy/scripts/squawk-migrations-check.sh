#!/usr/bin/env bash
# packages/envoy/scripts/squawk-migrations-check.sh
#
# The Squawk lint of the migrations a change adds, which //packages/envoy:squawk_migrations runs:
# BASE=<base> packages/envoy/scripts/squawk-migrations.sh, with SQUAWK the image run through Docker
# with no network and the checkout mounted read-only at /data. Pin the upstream image by digest.
#
# Usage, from anywhere in the checkout: squawk-migrations-check.sh <base>
#   <base>  the commit the change lands onto (bazel/edited-migrations-base.sh), which
#           //packages/envoy:squawk_migrations passes from LEGION_BASE_SHA.
#
# Exit 2 means no base was given or the check could not run.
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
