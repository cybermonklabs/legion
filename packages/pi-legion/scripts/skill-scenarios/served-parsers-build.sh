#!/usr/bin/env bash
set -euo pipefail

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
plan=$PWD/$3
output=$PWD/$4
files=$5
seeded=(${6:+"$PWD/$6" exec "$PWD/$7"})
shift 7

work=$(mktemp -d "$PWD/served-parsers-build.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$output"

export HOME=$work/home
export XDG_CONFIG_HOME=$HOME/.config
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
"$go" telemetry off

for served in "$@"; do
  IFS='=' read -r name source <<<"$served"
  mkdir -p "$work/sources/$name/packages"
  if [ "$name" = repository ]; then
    tar -c -h -T "$files" -f - | tar -x -C "$work/sources/$name" -f -
    export GOWORK=off
    if [ -f "$work/sources/$name/go.work" ]; then export GOWORK=$work/sources/$name/go.work; fi
  else
    cp -RL "$source/packages/envoy" "$work/sources/$name/packages/envoy"
    if [ -d "$source/dispatch" ]; then cp -RL "$source/dispatch" "$work/sources/$name/dispatch"; fi
    chmod -R u+w "$work/sources/$name"
    export GOWORK=off
  fi
  module=$work/sources/$name/packages/envoy
  mkdir -p "$module/.served-parsers" "$output/$name"
  if [ -d "$plan/$name/checkout" ]; then cp -RL "$plan/$name/checkout" "$output/$name/checkout"; fi
  for build in "$plan/$name"/*.build; do
    program=$(basename "$build" .build)
    planned=.served-parsers/$program.build
    cp -RL "$build" "$module/$planned"
    mapfile -t arguments <"$build/args"
    if ! (cd "$module" && "${seeded[@]}" "$go" build -overlay "$planned/overlay.json" -o "$output/$name/$program" "${arguments[@]}"); then
      glue=("$build/files"/*)
      echo "served-parsers-build.sh: go build of $program for $name failed, with the files the plan adds: ${glue[*]##*/}" >&2
      exit 1
    fi
  done
done
