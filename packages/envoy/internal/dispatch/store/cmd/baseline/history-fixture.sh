#!/usr/bin/env bash
set -euo pipefail

git=$1
go=$(readlink -f "$2")
downloader=$3
pinned=$4
out=$5
main=$6
depth=$7
source=$8
source_sha256=$9
release=${10}
release_sha256=${11}
umask 022
work=$(mktemp -d "${TMPDIR:-/tmp}/baseline-history.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/module" "$out"
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1 GIT_TERMINAL_PROMPT=0

repo=$work/repo
upstream=$work/upstream
"$git" init -q --bare --template= "$upstream"
"$git" -C "$upstream" remote add origin https://github.com/cybermonklabs/legion.git
"$git" -C "$upstream" fetch -q --no-tags --filter=blob:none --depth="$depth" origin "$main"
"$git" init -q --bare --template= "$repo"

{
  "$git" -C "$upstream" rev-list "$main"
  for pin in "$source" "$release"; do
    if ! "$git" -C "$upstream" merge-base --is-ancestor "$pin" "$main"; then
      printf 'baseline history: %s is not an ancestor of pinned main %s at depth %s\n' "$pin" "$main" "$depth" >&2
      exit 1
    fi
    "$git" -C "$upstream" rev-parse "$pin^{tree}"
    "$git" -C "$upstream" ls-tree -r -d --object-only "$pin"
    "$git" -C "$upstream" ls-tree --object-only "$pin" -- .gitattributes
    "$git" -C "$upstream" ls-tree --object-only "$pin:packages" -- .gitattributes
    "$git" -C "$upstream" rev-parse "$pin:packages/envoy"
    "$git" -C "$upstream" ls-tree -r -t --format='%(objecttype) %(objectname)' "$pin:packages/envoy" |
      while read -r type oid; do
        if [[ $type != commit ]]; then printf '%s\n' "$oid"; fi
      done
  done
} | LC_ALL=C sort -u > "$work/needed"

# Fetch the archive blobs as one batch; downloading history alone needs only commits and trees.
"$git" -C "$upstream" cat-file --batch-all-objects --batch-check='%(objectname)' --unordered |
  LC_ALL=C sort -u > "$work/present"
LC_ALL=C comm -23 "$work/needed" "$work/present" > "$work/missing"
if [[ -s "$work/missing" ]]; then
  "$git" -C "$upstream" -c fetch.negotiationAlgorithm=noop fetch -q --no-tags --no-write-fetch-head \
    --recurse-submodules=no --filter=blob:none --stdin origin < "$work/missing"
fi
GIT_NO_LAZY_FETCH=1 "$git" -C "$upstream" pack-objects --stdout --threads=1 --no-reuse-object < "$work/needed" |
  "$git" -C "$repo" index-pack --stdin
cp "$upstream/shallow" "$repo/shallow"
"$git" -C "$repo" update-ref refs/remotes/origin/main "$main"

check_archive() {
  local commit=$1 sum=$2
  if ! "$git" -C "$repo" -c tar.umask=0002 archive --format=tar "$commit" -- packages/envoy |
    sha256sum --check --status <(printf '%s  -\n' "$sum"); then
    printf 'baseline history: packages/envoy archive of %s does not match SHA-256 %s\n' "$commit" "$sum" >&2
    exit 1
  fi
}
check_archive "$source" "$source_sha256"
check_archive "$release" "$release_sha256"

tar -C "$work" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/repo.tar" repo

for file in go.mod go.sum; do
  "$git" -C "$repo" show "$source:packages/envoy/$file" > "$work/module/$file"
  if ! "$git" -C "$repo" show "$release:packages/envoy/$file" | cmp - "$work/module/$file"; then
    printf 'baseline history: %s differs between %s and %s; they need separate module proxies\n' "$file" "$source" "$release" >&2
    exit 1
  fi
done
bash "$downloader" "$go" "$pinned" "$work/module" "$out/goproxy" baseline_history released
