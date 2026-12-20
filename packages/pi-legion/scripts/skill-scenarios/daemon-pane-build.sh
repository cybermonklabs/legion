#!/usr/bin/env bash
# The action of daemon_pane_programs (daemon-pane.bzl): builds ./cmd/daemon-pane in this checkout's
# daemon module as daemon-pane.ts builds it at test time (goInDaemonModule), with an overlay that
# stands daemon-pane.go as cmd/daemon-pane/main.go: `go build` writes the program, and `go test -c
# -vet=off`, with testdata/daemon-pane_test.go as cmd/daemon-pane/main_test.go too, its test binary.
# It builds the program a third time, as daemon-pane-unkeyed, against the daemon less its key
# plan_guidance: internal/config/keytable.go stood by the table key-table-without.sh makes of it
# (daemon-pane.ts keyTableWithout, the same transform), which it keeps beside the program as
# keytable-without-plan_guidance.go, so a run whose overlay holds those bytes runs it.
#
# Usage (the rule writes it):
#   daemon-pane-build.sh <go> <proxy> <files> <output>
# <go> is the rules_go SDK's go; <proxy> the declared module tree (@go_module_proxy); <files> a file
# listing every declared input, one path from the execution root a line, each copied under that
# path; <output> the declared directory, which gets daemon-pane, daemon-pane.test,
# daemon-pane-unkeyed and keytable-without-plan_guidance.go.
#
# Go runs with a HOME, a build cache and a module cache of the action's own, and reads every module
# from the declared tree (GOPROXY=file://, GOSUMDB off: go.sum pins each): no step reaches the
# network. Both builds take -trimpath: the work directory is a fresh mktemp path, which Go would
# otherwise write into each binary, so two builds of one input would give two digests and every
# test that reads them would run again.
set -euo pipefail

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
files=$3
output=$PWD/$4

work=$(mktemp -d "$PWD/daemon-pane.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
# daemon-pane needs no C code, and the action declares no C compiler: with cgo off, no undeclared
# host compiler or libc takes part in a build the cache keys only on its declared inputs.
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOPROXY=file://$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''

module=$ws/packages/daemon
programs=$ws/packages/pi-legion/scripts/skill-scenarios
main=$module/cmd/daemon-pane/main.go
printf '{"Replace":{"%s":"%s"}}\n' "$main" "$programs/daemon-pane.go" >"$work/run.json"
printf '{"Replace":{"%s":"%s","%s":"%s"}}\n' "$main" "$programs/daemon-pane.go" \
  "$module/cmd/daemon-pane/main_test.go" "$programs/testdata/daemon-pane_test.go" >"$work/test.json"
"$go" -C "$module" build -trimpath -overlay "$work/run.json" -o "$output/daemon-pane" ./cmd/daemon-pane
"$go" -C "$module" test -c -trimpath -vet=off -overlay "$work/test.json" -o "$output/daemon-pane.test" ./cmd/daemon-pane
table=$module/internal/config/keytable.go
unkeyed=$output/keytable-without-plan_guidance.go
bash "$programs/key-table-without.sh" plan_guidance "$table" >"$unkeyed"
printf '{"Replace":{"%s":"%s","%s":"%s"}}\n' "$main" "$programs/daemon-pane.go" "$table" "$unkeyed" >"$work/unkeyed.json"
"$go" -C "$module" build -trimpath -overlay "$work/unkeyed.json" -o "$output/daemon-pane-unkeyed" ./cmd/daemon-pane
