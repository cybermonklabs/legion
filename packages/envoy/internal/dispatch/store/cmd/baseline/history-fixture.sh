#!/usr/bin/env bash
# Fetch the pinned part of main and keep only the Git objects and Go modules the proof reads.
set -euo pipefail

git=$PWD/$1
go=$(readlink -f "$PWD/$2")
downloader=$PWD/$3
pinned=$PWD/$4
out=$PWD/$5
main=$6
depth=$7
source=$8
source_sha256=$9
release=${10}
release_sha256=${11}
work=$(mktemp -d "${TMPDIR:-/tmp}/baseline-history.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/module" "$out"
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1

repo=$work/repo
upstream=$work/upstream
"$git" init -q --bare --template= "$upstream"
"$git" -C "$upstream" fetch -q --no-tags --depth="$depth" https://github.com/cybermonklabs/legion.git "$main"
"$git" init -q --bare --template= "$repo"

# Keep the original commits and both Envoy trees. Git archive builds an attribute index from
# the full tree before applying its path filter, so keep the other directory objects too, but
# none of their file contents except the ancestors' .gitattributes files. The fetched repo's
# shallow boundary records where this slice of main ends; the fixture has no remote or alternates.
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
    "$git" -C "$upstream" rev-list --objects --no-object-names "$pin:packages/envoy"
  done
} | LC_ALL=C sort -u |
  "$git" -C "$upstream" pack-objects --stdout --threads=1 --no-reuse-object |
  "$git" -C "$repo" index-pack --stdin
cp "$upstream/shallow" "$repo/shallow"
"$git" -C "$repo" update-ref refs/remotes/origin/main "$main"

# Check the exact archive the driver builds from, not only the IDs of the earlier commits.
check_archive() {
  local commit=$1 sum=$2
  if ! "$git" -C "$repo" -c tar.umask=0002 --attr-source="$commit" \
    archive --worktree-attributes --format=tar "$commit" -- packages/envoy |
    sha256sum --check --status <(printf '%s  -\n' "$sum"); then
    printf 'baseline history: packages/envoy archive of %s does not match SHA-256 %s\n' "$commit" "$sum" >&2
    exit 1
  fi
}
check_archive "$source" "$source_sha256"
check_archive "$release" "$release_sha256"

# A tar keeps HEAD and the rest of the bare repository as real files when Bazel
# supplies the fixture in the test's runfiles. Git does not accept a runfiles
# symlink to an ordinary HEAD file as a symbolic ref.
tar -C "$work" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/repo.tar" repo

# The pins have identical module files. The shared downloader checks every Go module against
# these historical sums. Compare both files before sharing one proxy between the builds.
for file in go.mod go.sum; do
  "$git" -C "$repo" show "$source:packages/envoy/$file" > "$work/module/$file"
  if ! "$git" -C "$repo" show "$release:packages/envoy/$file" | cmp - "$work/module/$file"; then
    printf 'baseline history: %s differs between %s and %s; they need separate module proxies\n' "$file" "$source" "$release" >&2
    exit 1
  fi
done
bash "$downloader" "$go" "$pinned" "$work/module" "$out/goproxy" baseline_history released
