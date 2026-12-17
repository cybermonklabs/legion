#!/usr/bin/env bash
# The Squawk lint of the migrations a change adds, which //packages/envoy:squawk_migrations runs:
# BASE=<base> .github/scripts/squawk-migrations.sh, with SQUAWK the Squawk image run through Docker
# with no network and the checkout mounted read-only at /data. The image is .github/ci-images.yaml's
# squawk row by digest; the script reads it from that file, so the row is the one source of the
# digest.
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
