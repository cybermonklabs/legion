#!/usr/bin/env bash
set -euo pipefail

destination=${1:-${TEST_UNDECLARED_OUTPUTS_DIR:?pack-check.sh: name a destination directory}}
cd "$(dirname "${BASH_SOURCE[0]}")/.."

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
contract=$(bash ../../scripts/daemon-contract.sh)
jq --argjson contract "$contract" '.omp.extensions = ["dist/legion.js"] | .legion.daemonApiVersion = $contract' package.json > "$scratch/package.json"
mv "$scratch/package.json" package.json
mkdir -p "$destination"
bun pm pack --destination "$destination"
tarballs=("$destination"/*.tgz)
[ "${#tarballs[@]}" -eq 1 ] && [ -f "${tarballs[0]}" ] ||
  { echo "pack-check.sh: $destination holds no one tarball after the pack" >&2; exit 1; }
tar -xzOf "${tarballs[0]}" package/package.json |
  jq -e --argjson contract "$contract" '.legion.daemonApiVersion == $contract' > /dev/null ||
  { echo "::error::the pi-legion tarball's package.json does not declare legion.daemonApiVersion $contract" >&2; exit 1; }
tar tzf "${tarballs[0]}" > "$scratch/listing"
for shipped in package/dist/legion.js package/dist/THIRD_PARTY_NOTICES package/dist/skills/legion-fast-feedback/SKILL.md package/dist/skills/legion-stalled-work/SKILL.md package/dist/skills/legion-retro/SKILL.md package/agents/deep-worker.md package/preload/not-dumpable.ts package/preload/make-not-dumpable.ts; do
  grep -qxF "$shipped" "$scratch/listing" || { echo "::error::the pi-legion tarball does not ship $shipped" >&2; exit 1; }
done
for envoy in package/dist/envoy.js package/dist/skills/dispatch-first/ package/dist/skills/using-dispatch/ package/dist/skills/asking-well/; do
  if grep -qF "$envoy" "$scratch/listing"; then
    echo "::error::the pi-legion tarball ships $envoy, which is the Envoy plugin's" >&2
    exit 1
  fi
done
echo "pack-check.sh: ${tarballs[0]} ships pi-legion's bundle, notices, skills, agents and preload, declares contract $contract, and holds nothing of the Envoy plugin's"
