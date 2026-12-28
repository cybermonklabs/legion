#!/usr/bin/env bash
set -euo pipefail

destination=${1:-${TEST_UNDECLARED_OUTPUTS_DIR:?pack-check.sh: name a destination directory}}
cd "$(dirname "${BASH_SOURCE[0]}")/.."

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
jq '.omp.extensions = ["dist/envoy.js"]' package.json > "$scratch/package.json"
mv "$scratch/package.json" package.json
mkdir -p "$destination"
bun pm pack --destination "$destination"
tarballs=("$destination"/*.tgz)
[ "${#tarballs[@]}" -eq 1 ] && [ -f "${tarballs[0]}" ] ||
  { echo "pack-check.sh: $destination holds no one tarball after the pack" >&2; exit 1; }
tar tzf "${tarballs[0]}" > "$scratch/listing"
for shipped in package/dist/envoy.js package/dist/THIRD_PARTY_NOTICES package/dist/skills/using-dispatch/SKILL.md package/dist/skills/asking-well/SKILL.md package/dist/session-front-door.js package/bin/omp-session-store-canary package/bin/omp-session-store-check package/bin/omp-session-store-lease-check; do
  grep -qxF "$shipped" "$scratch/listing" || { echo "::error::the pi-envoy tarball does not ship $shipped" >&2; exit 1; }
done
for legion in package/dist/legion.js package/agents/ package/dist/skills/legion-fast-feedback/ package/dist/skills/legion-stalled-work/ package/dist/skills/legion-retro/; do
  if grep -qF "$legion" "$scratch/listing"; then
    echo "::error::the pi-envoy tarball ships $legion, which is the Legion plugin's" >&2
    exit 1
  fi
done
tar xzf "${tarballs[0]}" -C "$scratch" package/dist/envoy.js
bun scripts/host-imports.ts "$scratch/package/dist/envoy.js"
echo "pack-check.sh: ${tarballs[0]} ships pi-envoy's bundle, notices and skills, nothing of the Legion plugin's, and imports from Oh My Pi only what every recorded host serves"
