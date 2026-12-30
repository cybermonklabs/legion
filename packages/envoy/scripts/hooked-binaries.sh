#!/usr/bin/env bash
# The action of hooked_test_binaries (hooked_binaries.bzl): forced-order.sh -build-only over the
# declared files, offline.
#
# Usage (the rule writes it):
#   hooked-binaries.sh <go> <proxy> <jq> <files> <seedcache> <seed> <module> <output> <package>...
# <go> is the rules_go SDK's go; <proxy> the declared module tree (@go_module_proxy); <jq> the
# pinned jq; <files> a file listing every declared input, one path from the execution root a line,
# each copied under that path; <seedcache> the program that serves <seed>, a go_module_seed's build
# cache; <module> the Go module's directory from the root; <output> the declared directory.
#
# Go runs with a HOME, a module cache and, over the seed, a build cache of the action's own, and
# reads every module from the declared tree (GOPROXY=file://, GOSUMDB off: go.sum and go.work.sum pin
# each), so no step reaches the network.
set -euo pipefail

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
jq=$(readlink -f "$3")
files=$4
seedcache=$PWD/$5
seed=$PWD/$6
module=$7
output=$PWD/$8
shift 8

work=$(mktemp -d "$PWD/hooked-binaries.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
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
export XDG_CONFIG_HOME="$HOME/.config"
mkdir -p "$XDG_CONFIG_HOME/go/telemetry"
echo off > "$XDG_CONFIG_HOME/go/telemetry/mode"

"$seedcache" exec "$seed" bash "$ws/packages/envoy/scripts/forced-order.sh" -C "$ws/$module" -norace -build-only "$output" "$@"
