#!/usr/bin/env bash
# The action of served_parsers (served-parsers.bzl): runs served-parsers.ts in a copy of the files
# the target declares, with the pinned Bun, the declared install and the rules_go SDK's go, and
# writes its builds into the target's output directory.
#
# Usage (the rule writes it):
#   served-parsers.sh <bun> <bun-checkout.sh> <install.tar> <go> <output> <files> <commit>...
# As bazel/bun/build.sh: <bun> is the pinned Bun, <bun-checkout.sh> and <install.tar> the declared
# install's publisher and archive, <files> a file listing every declared input, one path from the
# execution root a line. <go> is the SDK's go; <output> the declared directory.
#
# Go and git run with a HOME, a build cache and a module cache of the action's own, and fetch the
# served commit from the public origin and its modules from the module proxy: the action declares
# the network (the target's requires-network tag). The module proxy's answers are held to each
# module's go.sum line, so the network adds nothing the inputs do not name.
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
go=$(readlink -f "$4")
output=$PWD/$5
files=$6
shift 6

work=$(mktemp -d "$PWD/served-parsers.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

bash "$publisher" publish "$install" "$ws"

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
export GOPROXY=https://proxy.golang.org,direct

(cd "$ws/packages/pi-legion" && "$bun" scripts/skill-scenarios/served-parsers.ts "$output" "$@")
