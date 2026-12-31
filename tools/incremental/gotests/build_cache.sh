#!/usr/bin/env bash
# build_cache.sh <go> <gotests> <rewrite> <directory> (build_cache.bzl): fills the directory, a GOCACHE, with the standard library as
# go test compiles it, and as the plug-in does on its changed runtime.
set -euo pipefail
go=$(readlink -f "$1") gotests=$PWD/$2 rewrite=$PWD/$3 out=$PWD/$4
# The go command names what it keeps of a package outside its SDK by the directory of that package too. So this is the same directory
# each time where nobody else has it, as in Bazel's sandbox, whose /tmp is its own: the same input then gives the same names.
work=/tmp/gotests-build-cache
mkdir "$work" 2>/dev/null || work=$(mktemp -d)
# The plug-in leaves its changed runtime without the right to write, and its directory without that to list it.
trap 'chmod -R u+rwX "$work" && rm -rf "$work"' EXIT
mkdir "$work/project" "$work/tmp"
export GOROOT=${go%/bin/go} PATH=${go%/*}:$PATH HOME=$work TMPDIR=$work/tmp XDG_CACHE_HOME=$work/cache
# An entry can hold the path of another one, so the cache is filled there too. In the sandbox its own place has another path each time.
export GOCACHE=$work/filled GOPATH=$work/path GOENV=off GOFLAGS='' GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOWORK=off
cd "$work/project"
printf 'module example.com/library\n\ngo 1.27\n' > go.mod
{
  printf 'package library\n\nimport (\n\t"testing"\n\n'
  printf '\t_ "%s"\n' archive/zip bufio cmp crypto/sha256 embed encoding/binary encoding/hex encoding/json flag go/build log/slog \
    maps math/bits math/rand/v2 net/http os/exec os/signal os/user reflect regexp runtime/debug runtime/pprof slices strconv \
    sync/atomic testing/fstest testing/synctest unsafe
  printf ')\n\nfunc TestNothing(*testing.T) {}\n'
} > library_test.go
go test -count=1 . >&2
"$gotests" prepare -rewrite "$rewrite" -binary "$work/binary" -analysis "$work/analysis" . >&2
# An entry holds the time at which it was made, and the go command looks at that only in a test's result: without the times and the
# results, the same input gives the same bytes.
rm -f "$GOCACHE"/testexpire.txt "$GOCACHE"/trim.txt
find "$GOCACHE" -type f -name '*-a' -exec sed -i 's/.\{20\}$/                   0/' {} +
cp -R "$GOCACHE/." "$out"
