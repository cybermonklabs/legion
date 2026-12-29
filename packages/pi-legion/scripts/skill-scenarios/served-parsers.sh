#!/usr/bin/env bash
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
go=$(readlink -f "$4")
output=$PWD/$5
files=$6
shift 6

work=$(mktemp -d "$PWD/served-parsers.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

bash "$publisher" publish "$install" "$ws"

builds=()
for served in "$@"; do
  if [ "$served" = repository ]; then
    builds+=("repository=$ws")
    continue
  fi
  IFS='=' read -r commit source pinned <<<"$served"
  for file in go.mod go.sum; do
    if ! cmp -s "$source/packages/envoy/$file" "$pinned/$file"; then
      echo "served-parsers.sh: $pinned/$file is not $commit's packages/envoy/$file, which @go_module_proxy_served's tree must be made from: copy it from the commit" >&2
      exit 1
    fi
  done
  builds+=("$commit=$PWD/$source")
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
export GOPROXY=off
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''

(cd "$ws/packages/pi-legion" && "$bun" scripts/skill-scenarios/served-parsers.ts "$output" "${builds[@]}")
