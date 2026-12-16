#!/usr/bin/env bash
# The action of daemon_pane_programs (daemon-pane.bzl): builds ./cmd/daemon-pane in this checkout's
# daemon module as daemon-pane.ts builds it at test time (goInDaemonModule), with an overlay that
# stands daemon-pane.go as cmd/daemon-pane/main.go: `go build` writes the program, and `go test -c
# -vet=off`, with testdata/daemon-pane_test.go as cmd/daemon-pane/main_test.go too, its test binary.
#
# Usage (the rule writes it):
#   daemon-pane-build.sh <go> <files> <output>
# <go> is the rules_go SDK's go; <files> a file listing every declared input, one path from the
# execution root a line, each copied under that path; <output> the declared directory, which gets
# daemon-pane and daemon-pane.test.
#
# Go runs with a HOME, a build cache and a module cache of the action's own and fetches the modules
# the daemon module requires from the module proxy, each held to its go.sum line: the action
# declares the network (the target's requires-network tag).
set -euo pipefail

go=$(readlink -f "$1")
files=$2
output=$PWD/$3

work=$(mktemp -d "$PWD/daemon-pane.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOPROXY=https://proxy.golang.org,direct

module=$ws/packages/daemon
programs=$ws/packages/pi-legion/scripts/skill-scenarios
main=$module/cmd/daemon-pane/main.go
printf '{"Replace":{"%s":"%s"}}\n' "$main" "$programs/daemon-pane.go" >"$work/run.json"
printf '{"Replace":{"%s":"%s","%s":"%s"}}\n' "$main" "$programs/daemon-pane.go" \
  "$module/cmd/daemon-pane/main_test.go" "$programs/testdata/daemon-pane_test.go" >"$work/test.json"
"$go" -C "$module" build -overlay "$work/run.json" -o "$output/daemon-pane" ./cmd/daemon-pane
"$go" -C "$module" test -c -vet=off -overlay "$work/test.json" -o "$output/daemon-pane.test" ./cmd/daemon-pane
