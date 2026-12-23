# shellcheck shell=bash

nats_server_fetch=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.github/scripts/fetch-ci-tool.sh

fetch_nats_release() {
  local version=$1 out=$2 got
  "$nats_server_fetch" nats-server "$out" || return 1
  got=$("$out" --version 2>/dev/null) || got=''
  if [ "$got" != "nats-server: $version" ]; then
    rm -f -- "$out"
    echo "the nats-server row of .github/ci-tools.yaml gives ${got:-a nats-server that prints no version}, and this run asks for $version" >&2
    return 1
  fi
}

build_nats_server() {
  local envoy=$1 version=$2 out=$3 goroot pinned
  goroot=$(go -C "$envoy" env GOROOT) || return 1
  pinned=$(GOWORK=off GOROOT=$goroot "$goroot/bin/go" -C "$envoy" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) || return 1
  if [ "$pinned" != "$version" ]; then
    echo "$envoy/go.mod pins nats-server $pinned, and this run asks for $version" >&2
    return 1
  fi
  case $out in /*) ;; *) out=$PWD/$out ;; esac
  GOWORK=off GOFLAGS=-mod=readonly GOROOT=$goroot "$goroot/bin/go" -C "$envoy" build -o "$out" github.com/nats-io/nats-server/v2
}
