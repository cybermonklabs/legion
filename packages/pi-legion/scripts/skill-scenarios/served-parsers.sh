#!/usr/bin/env bash
# The action of served_parsers and repository_parsers (served-parsers.bzl): runs served-parsers.ts
# in a copy of the files the target declares, with the pinned Bun, the declared install and the
# rules_go SDK's go, and writes its builds into the target's output directory.
#
# Usage (the rules write it):
#   served-parsers.sh <bun> <bun-checkout.sh> <install.tar> <go> <proxy> <output> <files> (<commit>=<source>=<pinned>... | repository)
# As bazel/bun/build.sh: <bun> is the pinned Bun, <bun-checkout.sh> and <install.tar> the declared
# install's publisher and archive, <files> a file listing every declared input, one path from the
# execution root a line. <go> is the SDK's go; <proxy> the module tree its builds read
# (@go_module_proxy_served for served commits, @go_module_proxy for this checkout); <output> the
# declared directory. Each served commit names the root of its declared source (the directory that
# holds packages/envoy) and the directory of its checked-in go.mod and go.sum
# (bazel/tools/served-modules/<commit>), which must be the commit's own: they are what the module
# tree was made from. `repository` builds the copy's own packages/envoy (the declared Go sources of
# what the parsers import, and //:go_work) in workspace mode, as a test's go build does.
#
# No step reaches the network: go runs with GOPROXY=file://<proxy>, GOSUMDB off (go.sum pins every
# module the tree holds), a HOME, a build cache and a module cache of the action's own.
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
go=$(readlink -f "$4")
proxy=$(readlink -f "$5")
output=$PWD/$6
files=$7
shift 7

work=$(mktemp -d "$PWD/served-parsers.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$work/sources" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

bash "$publisher" publish "$install" "$ws"

builds=()
workspace=off
for served in "$@"; do
  if [ "$served" = repository ]; then
    builds+=("repository=$ws")
    workspace=$ws/go.work
    continue
  fi
  IFS='=' read -r commit source pinned <<<"$served"
  for file in go.mod go.sum; do
    if ! cmp -s "$source/packages/envoy/$file" "$pinned/$file"; then
      echo "served-parsers.sh: $pinned/$file is not $commit's packages/envoy/$file, which @go_module_proxy_served's tree must be made from: copy it from the commit" >&2
      exit 1
    fi
  done
  mkdir -p "$work/sources/$commit/packages"
  cp -RL "$source/packages/envoy" "$work/sources/$commit/packages/envoy"
  chmod -R u+w "$work/sources/$commit"
  builds+=("$commit=$work/sources/$commit")
done

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
ln -s "$go" "$work/bin/go"
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1
export GOROOT=${go%/bin/go}
# The parsers need no C code, so no undeclared host C compiler participates in their builds.
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOPROXY=file://$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
# A served commit builds alone; this checkout in the copy's workspace (go.work), as at test time.
export GOWORK=$workspace

(cd "$ws/packages/pi-legion" && "$bun" scripts/skill-scenarios/served-parsers.ts "$output" "${builds[@]}")
