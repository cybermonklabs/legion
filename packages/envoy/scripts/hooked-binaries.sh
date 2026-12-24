#!/usr/bin/env bash
set -euo pipefail

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
jq=$(readlink -f "$3")
files=$4
module=$5
output=$PWD/$6
shift 6

work=$(mktemp -d "$PWD/hooked-binaries.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
ln -s "$jq" "$work/bin/jq"

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOENV=off
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOPROXY=file://$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
export PATH="${go%/go}:$work/bin:$PATH"

bash "$ws/packages/envoy/scripts/forced-order.sh" -C "$ws/$module" -norace -build-only "$output" "$@"
