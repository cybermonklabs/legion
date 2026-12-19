# shellcheck shell=bash
# Sourced, never executed.

# .github/scripts/fetch-ci-tool.sh of this checkout, named when this file is sourced: a caller may
# build from the envoy module of an older tree, which has none.
nats_server_fetch=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.github/scripts/fetch-ci-tool.sh

# fetch_nats_release <version> <out>: puts at <out> the nats-server release the nats-server row of
# .github/ci-tools.yaml pins for this machine (fetch-ci-tool.sh, which holds the tarball to the
# row's sha256 and reads no module proxy), and refuses it, leaving nothing at <out>, where that
# release does not answer `nats-server --version` with <version>.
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

# build_nats_server <envoy module dir> <version> <out>: builds into <out> the nats-server that
# module's go.mod pins, refused where that pin is not <version>. It is `go build` of
# github.com/nats-io/nats-server/v2 in that module with no workspace, at the version its require
# names and from the checksums its go.sum holds, so it reads no list of versions from the module
# proxy, where `go install <package>@<version>` loads the newest release's go.mod and fails while
# a release is on the proxy and not yet in the checksum database. It builds a tree whose go.sum
# holds the sums of nats-server's own packages, as packages/envoy's does (its go.mod names
# nats-server as a tool), and refuses any other with Go's own "missing go.sum entry". The
# caller's CGO_ENABLED, GOOS and GOARCH reach the build.
build_nats_server() {
  local envoy=$1 version=$2 out=$3 goroot pinned
  # The toolchain's own go, under its own GOROOT: an activated mise shell exports mise's Go's
  # GOROOT, whose compiler a newer toolchain's go refuses.
  goroot=$(go -C "$envoy" env GOROOT) || return 1
  # shellcheck source=.github/scripts/ci-log-guard.sh
  . "$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)/.github/scripts/ci-log-guard.sh" || return 1
  pinned=$(GOWORK=off GOROOT=$goroot ci_log_guard_stderr "$goroot/bin/go" -C "$envoy" list -m -f '{{.Version}}' github.com/nats-io/nats-server/v2) || return 1
  if [ "$pinned" != "$version" ]; then
    echo "$envoy/go.mod pins nats-server $pinned, and this run asks for $version" >&2
    return 1
  fi
  case $out in /*) ;; *) out=$PWD/$out ;; esac
  GOWORK=off GOFLAGS=-mod=readonly GOROOT=$goroot ci_log_guard "$goroot/bin/go" -C "$envoy" build -o "$out" github.com/nats-io/nats-server/v2
}
