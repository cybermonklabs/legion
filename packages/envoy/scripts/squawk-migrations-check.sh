#!/usr/bin/env bash
# packages/envoy/scripts/squawk-migrations-check.sh
#
# envoy-go-build's step "Lint the migrations this change adds with Squawk"
# (.github/workflows/ci-job-envoy-go-build.yaml), as the step runs it: BASE=<base>
# .github/scripts/squawk-migrations.sh, with SQUAWK the Squawk image run through Docker with no
# network and the checkout mounted read-only at /data. The image is .github/ci-images.yaml's squawk
# row by digest, the row the step's literal reference names; the script reads it from that file, so
# the row is the one source of the digest.
#
# Usage, from anywhere in the checkout: squawk-migrations-check.sh <base>
#   <base>  the commit the change lands onto (.github/scripts/edited-migrations-base.sh), which
#           //packages/envoy:squawk_migrations passes from LEGION_BASE_SHA.
#
# Exits with squawk-migrations.sh's status (0 no added migration or no finding, 1 a finding, 2 it
# could not run), or 2 when no base is given or .github/ci-images.yaml holds no single squawk row.
set -euo pipefail

base=${1:-}
if [[ -z $base ]]; then
  echo "squawk-migrations-check.sh: no base commit; usage: squawk-migrations-check.sh <base>" >&2
  exit 2
fi
root=$(git rev-parse --show-toplevel)
cd "$root"
digests=$(yq -r '.images[] | select((.upstream // "") | test("^ghcr.io/sbdchd/squawk:")) | .digest' .github/ci-images.yaml)
if [[ -z $digests || $digests == *$'\n'* ]]; then
  echo "squawk-migrations-check.sh: .github/ci-images.yaml must hold exactly one ghcr.io/sbdchd/squawk row, and it holds: ${digests:-none}" >&2
  exit 2
fi
image="$(yq -r '.registry' .github/ci-images.yaml)@$digests"
BASE=$base SQUAWK="docker run --rm --network none -v $root:/data:ro $image" exec .github/scripts/squawk-migrations.sh
