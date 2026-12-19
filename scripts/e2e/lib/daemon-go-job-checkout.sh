#!/usr/bin/env bash
# daemon-go-job-checkout.sh <dir> <ref> [<bundle>]: makes <dir> the build Job's checkout of <ref>,
# a commit of GitHub's main, or the head of <bundle>, which holds the commits of <ref> that main
# lacks and names the commits of main they start from, its prerequisites. A clone would take every
# branch and tag, gigabytes through the cluster's NAT, so this fetches <ref>, or the prerequisites,
# at depth 1, and then main's commits down to them without their trees: origin/main and its merge
# base with HEAD read as in a clone, and git fetches another commit's object from GitHub when a
# test reads it. scripts/e2e/daemon-go-job.sh puts this file in the Job's tools.tar.
set -euo pipefail
dir=$1 ref=$2 bundle=${3:-}
git init -q "$dir"
cd "$dir"
git remote add origin https://github.com/cybermonklabs/legion
wants=("$ref")
if [ -n "$bundle" ]; then
  # A prerequisite is a header line "-<commit id> <subject>"; the header ends at its first blank line.
  mapfile -t wants < <(sed -n '/^$/q; s/^-\([0-9a-f]\{40\}\)\( .*\)\{0,1\}$/\1/p' "$bundle")
fi
if [ "${#wants[@]}" -gt 0 ]; then git fetch --depth 1 --no-tags origin "${wants[@]}"; fi
if [ -n "$bundle" ]; then
  git bundle verify "$bundle"
  mapfile -t heads < <(git bundle list-heads "$bundle" | awk '{print "+" $2 ":refs/bundle/" NR}')
  git fetch "$bundle" "${heads[@]}"
fi
git checkout --detach "$ref"
git fetch --filter=tree:0 --no-tags origin +refs/heads/main:refs/remotes/origin/main
