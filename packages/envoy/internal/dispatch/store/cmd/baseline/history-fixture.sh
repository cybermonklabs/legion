#!/usr/bin/env bash
set -euo pipefail

git=$PWD/$1
go=$(readlink -f "$PWD/$2")
downloader=$PWD/$3
pinned=$PWD/$4
out=$PWD/$5
source_main=$PWD/$6
release_main=$PWD/$7
main=$8
depth=$9
release=${10}
shift 10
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
mkdir -p "$work/home" "$work/goproxy" "$out/drivers"
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_NO_REPLACE_OBJECTS=1

repo=$work/repo
upstream=$work/upstream
"$git" init -q --bare --template= "$upstream"
"$git" -C "$upstream" config core.repositoryformatversion 1
"$git" -C "$upstream" config extensions.partialClone origin
"$git" -C "$upstream" config remote.origin.url https://github.com/cybermonklabs/legion.git
"$git" -C "$upstream" config remote.origin.promisor true
"$git" -C "$upstream" config remote.origin.partialCloneFilter blob:none
"$git" -C "$upstream" fetch -q --no-tags --depth="$depth" --filter=blob:none origin "$main"
export GIT_NO_LAZY_FETCH=1

for pin in "${pins[@]}"; do
  if ! "$git" -C "$upstream" merge-base --is-ancestor "$pin" "$main"; then
    printf 'baseline history: %s is not an ancestor of pinned main %s at depth %s\n' "$pin" "$main" "$depth" >&2
    exit 1
  fi
done

attributes() {
  "$git" -C "$upstream" ls-tree --object-only "$1" -- .gitattributes
  "$git" -C "$upstream" ls-tree --object-only "$1:packages" -- .gitattributes
}
"$git" init -q --bare --template= "$repo"
{
  "$git" -C "$upstream" rev-list "$main"
  for pin in "${pins[@]}"; do
    "$git" -C "$upstream" rev-parse "$pin^{tree}"
    "$git" -C "$upstream" ls-tree -r -d --object-only "$pin"
    attributes "$pin"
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

for i in "${!pins[@]}"; do
  if ! "$git" -C "$repo" -c tar.umask=0002 archive --format=tar "${pins[i]}" -- packages/envoy |
    sha256sum --check --status <(printf '%s  -\n' "${sums[i]}"); then
    printf 'baseline history: packages/envoy archive of %s does not match SHA-256 %s\n' "${pins[i]}" "${sums[i]}" >&2
    exit 1
  fi
done

tar -C "$work" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$out/repo.tar" repo

for pin in "${pins[@]}"; do
  module=$work/module/$pin
  mkdir -p "$module"
  for file in go.mod go.sum; do
    "$git" -C "$repo" show "$pin:packages/envoy/$file" > "$module/$file"
  done
  proxy=$work/proxy/$(cat "$module/go.mod" "$module/go.sum" | sha256sum | cut -c1-64)
  if [[ ! -d $proxy ]]; then
    bash "$downloader" "$go" "$pinned" "$module" "$proxy" baseline_history released
    tar -C "$proxy" -cf - . | tar -C "$work/goproxy" --skip-old-files -xf -
  fi
done

export GOROOT="${go%/bin/go}" GOCACHE="$work/gocache" GOMODCACHE="$work/modcache" GOPATH="$work/path" \
  GOENV=off GOFLAGS=-modcacherw GOWORK=off GOTOOLCHAIN=local GOPROXY="file://$work/goproxy" GOSUMDB=off CGO_ENABLED=0
for pin in "${pins[@]}"; do
  driver=source-$pin
  driver_main=$source_main
  if [[ $pin == "$release" ]]; then
    driver=release-$pin
    driver_main=$release_main
  fi
  tree=$work/driver/$pin
  mkdir -p "$tree"
  "$git" -C "$repo" -c tar.umask=0002 archive --format=tar "$pin" -- packages/envoy | tar -C "$tree" -xf -
  package=$tree/packages/envoy/internal/dispatch/store/cmd/baselinedriver
  mkdir -p "$package"
  cp "$driver_main" "$package/main.go"
  (cd "$package" && "$go" build -trimpath -tags "commit_$pin" -o "$out/drivers/$driver" .)
done
