#!/usr/bin/env bash
set -euo pipefail

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
files=$3
output=$PWD/$4

work=$(mktemp -d "$PWD/daemon-pane.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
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
