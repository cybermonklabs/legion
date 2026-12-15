# shellcheck shell=bash
# Sourced, never executed.

# build_nats_server <envoy module dir> <version> <out>: builds into <out> the nats-server that
# module's go.mod pins, from its own go.mod and go.sum, and refuses where that pin is not
# <version>. `go install github.com/nats-io/nats-server/v2@<version>` would first ask the module
# proxy for nats-server's newest release, to report a deprecation, and fails while that release is
# on the proxy and not yet in the checksum database. The caller's CGO_ENABLED, GOOS and GOARCH
# reach the build.
build_nats_server() {
  local envoy=$1 version=$2 out=$3 goroot pinned
  # The toolchain's own go, under its own GOROOT. mise's go shim replaces a caller's GOBIN when
  # go.set_gobin is true, and an activated shell exports mise's Go's GOROOT, whose compiler a
  # newer toolchain's go refuses.
  goroot=$(go -C "$envoy" env GOROOT) || return 1
  pinned=$(GOWORK=off GOROOT=$goroot "$goroot/bin/go" -C "$envoy" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) || return 1
  if [ "$pinned" != "$version" ]; then
    echo "$envoy/go.mod pins nats-server $pinned, and this run asks for $version" >&2
    return 1
  fi
  GOWORK=off GOROOT=$goroot "$goroot/bin/go" -C "$envoy" build -o "$out" github.com/nats-io/nats-server/v2
}
