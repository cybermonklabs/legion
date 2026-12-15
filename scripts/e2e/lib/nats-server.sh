# shellcheck shell=bash
# Sourced, never executed.

# go-build-module.sh of this checkout, named when this file is sourced: a caller may build from the
# envoy module of an older tree, which has none.
nats_server_build_module=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/go-build-module.sh

# build_nats_version <version> <out>: builds nats-server <version> into <out>, as
# `go install github.com/nats-io/nats-server/v2@<version>` builds it, from nats-server's own go.mod
# and go.sum, with no lookup of its newest release (go-build-module.sh). The caller's CGO_ENABLED,
# GOOS and GOARCH reach the build.
build_nats_version() {
  sh "$nats_server_build_module" github.com/nats-io/nats-server/v2 "$1" github.com/nats-io/nats-server/v2 "$2"
}

# build_nats_server <envoy module dir> <version> <out>: build_nats_version of the nats-server that
# module's go.mod pins, refused where that pin is not <version>.
build_nats_server() {
  local envoy=$1 version=$2 out=$3 goroot pinned
  # The toolchain's own go, under its own GOROOT: an activated mise shell exports mise's Go's
  # GOROOT, whose compiler a newer toolchain's go refuses.
  goroot=$(go -C "$envoy" env GOROOT) || return 1
  pinned=$(GOWORK=off GOROOT=$goroot "$goroot/bin/go" -C "$envoy" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) || return 1
  if [ "$pinned" != "$version" ]; then
    echo "$envoy/go.mod pins nats-server $pinned, and this run asks for $version" >&2
    return 1
  fi
  build_nats_version "$version" "$out"
}
