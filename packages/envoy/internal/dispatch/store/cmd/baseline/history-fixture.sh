#!/usr/bin/env bash
set -euo pipefail

git=$1
go=$(readlink -f "$2")
downloader=$3
pinned=$4
out=$5
main=$6
depth=$7
shift 7
umask 022
work=$(mktemp -d "${TMPDIR:-/tmp}/baseline-history.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$out"
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1 GIT_TERMINAL_PROMPT=0
phase() { printf 'baseline history: %s at %ss\n' "$1" "$SECONDS" >&2; }

phase "fetching $depth commits of history without blobs"
repo=$work/repo
upstream=$work/upstream
"$git" init -q --bare --template= "$upstream"
"$git" -C "$upstream" remote add origin https://github.com/cybermonklabs/legion.git
"$git" -C "$upstream" fetch -q --no-tags --filter=blob:none --depth="$depth" origin "$main"
export GIT_NO_LAZY_FETCH=1
"$git" init -q --bare --template= "$repo"

phase 'listing the objects of the pinned trees'
{
  "$git" -C "$upstream" rev-list "$main"
  for pin in "${@%%=*}"; do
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
      awk '$1 != "commit" { print $2 }'
    if "$git" -C "$upstream" rev-parse -q --verify "$pin:dispatch/internal" > /dev/null; then
      "$git" -C "$upstream" ls-tree --object-only "$pin:dispatch" -- .gitattributes
      "$git" -C "$upstream" ls-tree -r -t --format='%(objecttype) %(objectname)' "$pin:dispatch/internal" |
        awk '$1 != "commit" { print $2 }'
    fi
  done
} | LC_ALL=C sort -u > "$work/needed"

phase 'fetching the blobs of the pinned trees'
# Fetch the archive blobs as one batch; downloading history alone needs only commits and trees.
"$git" -C "$upstream" cat-file --batch-all-objects --batch-check='%(objectname)' --unordered |
  LC_ALL=C sort -u > "$work/present"
LC_ALL=C comm -23 "$work/needed" "$work/present" > "$work/missing"
if [[ -s "$work/missing" ]]; then
  "$git" -C "$upstream" -c fetch.negotiationAlgorithm=noop fetch -q --no-tags --no-write-fetch-head \
    --recurse-submodules=no --filter=blob:none --stdin origin < "$work/missing"
fi
phase 'packing the pinned objects'
"$git" -C "$upstream" pack-objects --stdout --threads=1 --no-reuse-object < "$work/needed" |
  "$git" -C "$repo" index-pack --stdin
cp "$upstream/shallow" "$repo/shallow"
"$git" -C "$repo" update-ref refs/remotes/origin/main "$main"

needs_dispatch() {
  "$git" -C "$repo" grep -q -F -e '=> ../../dispatch/internal' "$1" -- packages/envoy/go.mod
}

check_archive() {
  local commit=${1%%=*} sum=${1#*=} trees=(packages/envoy)
  if needs_dispatch "$commit"; then trees+=(dispatch/internal); fi
  if ! "$git" -C "$repo" --attr-source="$commit" -c tar.umask=0002 archive --worktree-attributes --format=tar "$commit" -- "${trees[@]}" |
    sha256sum --check --status <(printf '%s  -\n' "$sum"); then
    printf 'baseline history: the archive of %s does not match SHA-256 %s\n' "$commit" "$sum" >&2
    exit 1
  fi
}
phase 'checking the pinned archives'
for pin in "$@"; do check_archive "$pin"; done

tar -C "$work" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/repo.tar" repo

for pin in "${@%%=*}"; do
  mkdir -p "$work/sums/$pin"
  "$git" -C "$repo" show "$pin:packages/envoy/go.sum" > "$work/sums/$pin/go.sum"
  if needs_dispatch "$pin"; then
    mkdir -p "$work/sums/$pin/dispatch"
    "$git" -C "$repo" show "$pin:dispatch/internal/go.sum" > "$work/sums/$pin/dispatch/go.sum"
  fi
done
phase 'downloading the Go modules every pinned go.sum names'
bash "$downloader" "$go" "$pinned" "$work/sums" "$out/goproxy" baseline_history sums
phase finished
