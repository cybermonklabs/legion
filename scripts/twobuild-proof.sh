#!/usr/bin/env bash

main() {
  set -euo pipefail
  local out=/work/twobuild-proof root bin
  root=$(git rev-parse --show-toplevel)
  [[ $root == /work/* ]] || { printf 'twobuild-proof: run only in a remote scratch checkout under /work\n' >&2; return 2; }
  [[ $# == 0 ]] || { printf 'usage: scripts/twobuild-proof.sh\n' >&2; return 2; }
  mkdir -p "$out"
  bin="$out/bin"
  mkdir -p "$bin"
  source "$root/.github/scripts/ci-tools.sh"
  ci_tools_fetch bazel "$bin/bazel"
  chmod 755 "$bin/bazel"
  python3 "$root/scripts/twobuild-proof.py" --bazel "$bin/bazel" --out "$out"
}

main "$@"
