#!/usr/bin/env bash
# Fetch the pinned part of main and keep only the Git objects and Go modules the proof reads.
#   history-fixture.sh <git> <go> <module-proxy.sh> <go-module-pinned.sh> <out> <main> <depth> <pin>=<sha256>...
# Each pin is a commit the proof builds or reads, with the SHA-256 of its packages/envoy archive.
set -euo pipefail

git=$PWD/$1
go=$(readlink -f "$PWD/$2")
downloader=$PWD/$3
pinned=$PWD/$4
out=$PWD/$5
main=$6
depth=$7
shift 7
if (($# == 0)); then
  echo 'baseline history: no pin given' >&2
  exit 2
fi
pins=()
sums=()
for pin in "$@"; do
  pins+=("${pin%%=*}")
  sums+=("${pin#*=}")
done
work=$(mktemp -d "${TMPDIR:-/tmp}/baseline-history.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$out/goproxy"
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1

# The pins lie hundreds of commits apart, so main is fetched without file contents, and the
# contents the pins need are fetched in one request, as a partial clone's lazy fetch asks for them.
repo=$work/repo
upstream=$work/upstream
"$git" init -q --bare --template= "$upstream"
"$git" -C "$upstream" config core.repositoryformatversion 1
"$git" -C "$upstream" config extensions.partialClone origin
"$git" -C "$upstream" config remote.origin.url https://github.com/cybermonklabs/legion.git
"$git" -C "$upstream" config remote.origin.promisor true
"$git" -C "$upstream" config remote.origin.partialCloneFilter blob:none
"$git" -C "$upstream" fetch -q --no-tags --depth="$depth" --filter=blob:none origin "$main"
# Every later read of a missing object fails rather than fetch it on its own: a pin below the depth
# or off main would otherwise fetch its history before the check below refuses it, and a blob the
# one request below missed would be fetched one request at a time.
export GIT_NO_LAZY_FETCH=1

for pin in "${pins[@]}"; do
  if ! "$git" -C "$upstream" merge-base --is-ancestor "$pin" "$main"; then
    printf 'baseline history: %s is not an ancestor of pinned main %s at depth %s\n' "$pin" "$main" "$depth" >&2
    exit 1
  fi
done

# Git archive builds an attribute index from the full tree before applying its path filter, so
# the fixture keeps every directory object of a pin, but no file contents except the Envoy tree's
# and its ancestors' .gitattributes files.
attributes() {
  "$git" -C "$upstream" ls-tree --object-only "$1" -- .gitattributes
  "$git" -C "$upstream" ls-tree --object-only "$1:packages" -- .gitattributes
}
for pin in "${pins[@]}"; do
  attributes "$pin"
  "$git" -C "$upstream" rev-list --objects --no-object-names --missing=print "$pin:packages/envoy" | sed -n 's/^?//p'
done | LC_ALL=C sort -u |
  "$git" -C "$upstream" -c fetch.negotiationAlgorithm=noop fetch -q --no-tags --no-write-fetch-head \
    --recurse-submodules=no --filter=blob:none --stdin origin

# The fetched repo's shallow boundary records where this slice of main ends; the fixture keeps the
# commits down to it and has no remote or alternates.
"$git" init -q --bare --template= "$repo"
{
  "$git" -C "$upstream" rev-list "$main"
  for pin in "${pins[@]}"; do
    "$git" -C "$upstream" rev-parse "$pin^{tree}"
    "$git" -C "$upstream" ls-tree -r -d --object-only "$pin"
    attributes "$pin"
    "$git" -C "$upstream" rev-list --objects --no-object-names "$pin:packages/envoy"
  done
} | LC_ALL=C sort -u |
  "$git" -C "$upstream" pack-objects --stdout --threads=1 --no-reuse-object |
  "$git" -C "$repo" index-pack --stdin
cp "$upstream/shallow" "$repo/shallow"
"$git" -C "$repo" update-ref refs/remotes/origin/main "$main"

# Check the exact archive the driver builds from, not only the IDs of the earlier commits.
for i in "${!pins[@]}"; do
  if ! "$git" -C "$repo" -c tar.umask=0002 archive --format=tar "${pins[i]}" -- packages/envoy |
    sha256sum --check --status <(printf '%s  -\n' "${sums[i]}"); then
    printf 'baseline history: packages/envoy archive of %s does not match SHA-256 %s\n' "${pins[i]}" "${sums[i]}" >&2
    exit 1
  fi
done

# A tar keeps HEAD and the rest of the bare repository as real files when Bazel
# supplies the fixture in the test's runfiles. Git does not accept a runfiles
# symlink to an ordinary HEAD file as a symbolic ref.
tar -C "$work" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/repo.tar" repo

# The shared downloader checks every Go module against one pair of module files' historical sums,
# so it runs once for each distinct pair the pins hold. It writes each module version as the same
# .mod, .zip and .info files whichever pair names it, so the proxies merge into one.
for pin in "${pins[@]}"; do
  module=$work/module/$pin
  mkdir -p "$module"
  for file in go.mod go.sum; do
    "$git" -C "$repo" show "$pin:packages/envoy/$file" > "$module/$file"
  done
  proxy=$work/proxy/$(cat "$module/go.mod" "$module/go.sum" | sha256sum | cut -c1-64)
  if [[ ! -d $proxy ]]; then
    bash "$downloader" "$go" "$pinned" "$module" "$proxy" baseline_history released
    tar -C "$proxy" -cf - . | tar -C "$out/goproxy" --skip-old-files -xf -
  fi
done
