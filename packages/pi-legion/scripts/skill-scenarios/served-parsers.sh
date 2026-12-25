#!/usr/bin/env bash
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
go=$(readlink -f "$4")
proxy=$(readlink -f "$5")
output=$PWD/$6
files=$7
go_cache=$8
shift 8

work=$(mktemp -d "$PWD/served-parsers.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$work/sources" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
mkdir -p "$work/go-build"
cp -aL --reflink=auto -- "$go_cache/." "$work/go-build/"
chmod -R u+w -- "$work/go-build"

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
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOPROXY=file://$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
export GOWORK=$workspace

(cd "$ws/packages/pi-legion" && "$bun" scripts/skill-scenarios/served-parsers.ts "$output" "${builds[@]}")
