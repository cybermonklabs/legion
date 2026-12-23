#!/usr/bin/env bash
set -euo pipefail

tarball=${1:?pack-check.sh: name the Pi Legion tarball}
tarball=$(realpath -e -- "$tarball")
cd "$(dirname "${BASH_SOURCE[0]}")/.."

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
contract=$(bash ../../scripts/daemon-contract.sh)
tar -xzOf "$tarball" package/package.json |
  jq -e --argjson contract "$contract" '.legion.daemonApiVersion == $contract' > /dev/null ||
  { echo "::error::the pi-legion tarball's package.json does not declare legion.daemonApiVersion $contract" >&2; exit 1; }
tar tzf "$tarball" > "$scratch/listing"
for shipped in package/dist/legion.js package/dist/THIRD_PARTY_NOTICES package/dist/skills/legion-fast-feedback/SKILL.md package/dist/skills/legion-stalled-work/SKILL.md package/dist/skills/legion-retro/SKILL.md package/agents/deep-worker.md; do
  grep -qxF "$shipped" "$scratch/listing" || { echo "::error::the pi-legion tarball does not ship $shipped" >&2; exit 1; }
done
for envoy in package/dist/envoy.js package/dist/skills/dispatch-first/ package/dist/skills/using-dispatch/ package/dist/skills/asking-well/; do
  if grep -qF "$envoy" "$scratch/listing"; then
    echo "::error::the pi-legion tarball ships $envoy, which is the Envoy plugin's" >&2
    exit 1
  fi
done
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  cp -- "$tarball" "$TEST_UNDECLARED_OUTPUTS_DIR/"
fi
echo "pack-check.sh: $tarball ships pi-legion's bundle, notices, skills and agents, declares contract $contract, and holds nothing of the Envoy plugin's"
