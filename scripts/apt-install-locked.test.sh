#!/usr/bin/env bash
# Exercise the actual installer in disposable containers, never the host's /etc.
# Both native captures are replayed on the host platform; this is not a claim of
# native cross-execution, signed-index verification or a built image.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"
# shellcheck source=scripts/testdata/apt-lock/replay-lib.sh
source "$script_dir/testdata/apt-lock/replay-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
for architecture in amd64 arm64; do
  echo "case: actual installer replays captured $architecture command boundaries in isolation"
  status=0
  apt_replay_run "$script_dir" "$work" installer "$architecture" || status=$?
  check 'installer baseline, pre-install refusals, post-install version check and restoration controls pass' "$(is "$status" 0)"
done
summary 'apt-install-locked captured transactions, strict checksums and source restoration'
