#!/usr/bin/env bash
# The graph target //packages/pi-legion:pack and the release's pack (release.yaml's
# pi_legion_build job), which is also that job's build: the manifest pointed at the one bundle,
# then scripts/pi-plugin-prepack.sh, which bundles legion.ts, writes dist/THIRD_PARTY_NOTICES
# (failing the pack on a bundled package whose license cannot be determined) and stages this
# plugin's role-catalog skills. The listing shows the tarball ships those, its agents/, and nothing of the
# Envoy plugin's: no envoy.js, none of its skills. The manifest declares this tree's daemon API
# contract as `legion.daemonApiVersion` (scripts/daemon-contract.sh), as every pack writes it: the
# committed manifest names none, and the daemon built from this tree requires it.
#
# It rewrites package.json, so it runs in a copy of the package (the target's). The tarball goes
# to <destination>, by default the target's undeclared outputs. The test-arm64 leg retains it
# in bazel-bep-<job>-<leg>: find //packages/pi-legion:pack in ordinary/bep.json, then test.outputs
# beside that result's test.log, rather than assuming a leg number.
#
# Usage: scripts/pack-check.sh [destination]
. "$(dirname "${BASH_SOURCE[0]}")/../../../.github/scripts/ci-log-command.sh" || exit "$?"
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
  { { printf '%s' "the pi-legion tarball's package.json does not declare legion.daemonApiVersion $contract" | ci_log_command error || exit "$?"; }; exit 1; }
tar tzf "${tarballs[0]}" > "$scratch/listing"
for shipped in package/dist/legion.js package/dist/THIRD_PARTY_NOTICES package/dist/skills/legion-fast-feedback/SKILL.md package/dist/skills/legion-stalled-work/SKILL.md package/dist/skills/legion-retro/SKILL.md package/agents/deep-worker.md; do
  grep -qxF "$shipped" "$scratch/listing" || { { printf '%s' "the pi-legion tarball does not ship $shipped" | ci_log_command error || exit "$?"; }; exit 1; }
done
for envoy in package/dist/envoy.js package/dist/skills/dispatch-first/ package/dist/skills/using-dispatch/ package/dist/skills/asking-well/; do
  if grep -qF "$envoy" "$scratch/listing"; then
    { printf '%s' "the pi-legion tarball ships $envoy, which is the Envoy plugin's" | ci_log_command error || exit "$?"; }
    exit 1
  fi
done
echo "pack-check.sh: ${tarballs[0]} ships pi-legion's bundle, notices, skills and agents, declares contract $contract, and holds nothing of the Envoy plugin's"
