#!/usr/bin/env bash
# The graph target //packages/pi-envoy:pack and the release's pack (release.yaml's
# pi_envoy_build job): the manifest pointed at the one bundle, then scripts/pi-plugin-prepack.sh,
# which bundles envoy.ts, writes dist/THIRD_PARTY_NOTICES (failing the pack on a bundled package
# whose license cannot be determined) and stages this plugin's skills. The listing shows
# the tarball ships those and nothing of the Legion plugin's: no legion.js, no agents/, none of
# its skills. Then scripts/host-imports.ts checks the shipped bundle's imports from @oh-my-pi/*
# against what upstream Oh My Pi serves an extension (scripts/host-exports.json), since upstream
# refuses to load the whole extension for one import it does not serve.
#
# It rewrites package.json, so it runs in a copy of the package (the target's). The tarball goes
# to <destination>, by default the target's undeclared outputs. The test-x86_64 leg retains it
# in bazel-bep-<job>-<leg>: find //packages/pi-envoy:pack in ordinary/bep.json, then test.outputs
# beside that result's test.log, rather than assuming a leg number.
#
# Usage: scripts/pack-check.sh [destination]
. "$(dirname "${BASH_SOURCE[0]}")/../../../.github/scripts/ci-log-command.sh" || exit "$?"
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
for shipped in package/dist/envoy.js package/dist/THIRD_PARTY_NOTICES package/dist/skills/using-dispatch/SKILL.md package/dist/skills/asking-well/SKILL.md; do
  grep -qxF "$shipped" "$scratch/listing" || { { printf '%s' "the pi-envoy tarball does not ship $shipped" | ci_log_command error || exit "$?"; }; exit 1; }
done
for legion in package/dist/legion.js package/agents/ package/dist/skills/legion-fast-feedback/ package/dist/skills/legion-stalled-work/ package/dist/skills/legion-retro/; do
  if grep -qF "$legion" "$scratch/listing"; then
    { printf '%s' "the pi-envoy tarball ships $legion, which is the Legion plugin's" | ci_log_command error || exit "$?"; }
    exit 1
  fi
done
tar xzf "${tarballs[0]}" -C "$scratch" package/dist/envoy.js
if bun scripts/host-imports.ts "$scratch/package/dist/envoy.js" 2> "$scratch/host-imports.err"; then
  cat "$scratch/host-imports.err" >&2
else
  while IFS= read -r failure; do
    [ -z "$failure" ] || { printf '%s' "$failure" | ci_log_command error || exit "$?"; }
  done < "$scratch/host-imports.err"
  exit 1
fi
echo "pack-check.sh: ${tarballs[0]} ships pi-envoy's bundle, notices and skills, nothing of the Legion plugin's, and imports from Oh My Pi only what every recorded host serves"
