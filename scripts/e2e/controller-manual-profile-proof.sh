#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_OMP:?native runner must supply the pinned Oh My Pi}"
[[ $LEGION_TEST_OMP == /* && -x $LEGION_TEST_OMP ]]
work=$(mktemp -d "${RUNNER_TEMP:?}/controller-profile.XXXXXXXX")
mkdir -p "$work/home/.omp"
profile=manual-packs
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
for package in pi-envoy pi-legion; do
  manifest=$(bash scripts/e2e/lib/install-plugin-profile.sh --package "$package" --profile "$profile" --home "$work/home" --dest "$work/$package" --omp-path "$LEGION_TEST_OMP")
  case $manifest in
    "$work/home/.omp/profiles/$profile/plugins/node_modules/@sjawhar/$package/package.json") ;;
    *) printf 'unexpected installed manifest for %s: %s\n' "$package" "$manifest" >&2; exit 1 ;;
  esac
  [[ $(realpath -- "$manifest") == "$work/$package/package.json" ]]
  entry=$(jq -er --arg package "@sjawhar/$package" 'select(.name == $package) | .omp.extensions | select(length == 1) | .[0] | select(startswith("dist/"))' "$manifest")
  [[ -s "$work/$package/$entry" ]]
  printf 'installed locally packed %s: %s\n' "$package" "$entry"
done
