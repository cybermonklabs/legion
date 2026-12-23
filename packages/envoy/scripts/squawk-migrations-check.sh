#!/usr/bin/env bash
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
