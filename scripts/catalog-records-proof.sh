#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
case "$root" in
  /work/*) ;;
  *) printf '%s\n' 'catalog-records-proof: run this driver in the remote throwaway checkout under /work.' >&2; exit 64 ;;
esac
if [ "$#" -ne 0 ]; then
  printf '%s\n' 'usage: scripts/catalog-records-proof.sh' >&2
  exit 64
fi
out=/work/catalog-proof
mkdir -p "$out/bin"
source "$root/.github/scripts/ci-tools.sh"
ci_tools_fetch bazel "$out/bin/bazel"
chmod 755 "$out/bin/bazel"
exec python3 "$root/scripts/catalog-records-proof.py" "$root" "$out/bin/bazel"
