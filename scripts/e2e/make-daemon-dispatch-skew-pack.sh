#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 3 ]]; then
  echo "usage: $0 <clone> <commit> <new-pack-file>" >&2
  exit 2
fi
clone=$1 out=$3
commit=$(git -C "$clone" rev-parse --verify --end-of-options "$2^{commit}")
tree=$(git -C "$clone" rev-parse "$commit^{tree}")
tmp=$(mktemp -- "$out.XXXXXXXX")
trap 'rm -f -- "$tmp"' EXIT
{
  printf '%s\n' "$commit" "$tree"
  git -C "$clone" ls-tree -rt --format='%(objectmode) %(objectname)' "$tree" |
    awk '$1 != "160000" {print $2}'
} | LC_ALL=C sort -u | git -C "$clone" -c pack.threads=1 pack-objects \
  --stdout --no-reuse-delta --no-reuse-object --window-memory=64m >"$tmp"
ln -T -- "$tmp" "$out"
printf '%s %s %s\n' "$commit" "$tree" "$out"
