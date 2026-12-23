# shellcheck shell=bash
# Sourced, never executed.

# build_nats_server <envoy module dir> <version> <out>: builds into <out> the nats-server that
# module's go.mod links, refused where the version it requires is not <version>. It is `go build`
# of github.com/nats-io/nats-server/v2 in that module with no workspace, at the version its require
# names, or, where its go.mod replaces nats-server, at the module version the replace names (the
# nats-server fork's release, whose VERSION is still the required one), and from the checksums its
# go.sum holds, so it reads no list of versions from the module proxy, where `go install
# <package>@<version>` loads the newest release's go.mod and fails while a release is on the proxy
# and not yet in the checksum database. It builds a tree whose go.sum holds the sums of
# nats-server's own packages, as packages/envoy's does (its go.mod names nats-server as a tool),
# and refuses any other with Go's own "missing go.sum entry". The caller's CGO_ENABLED, GOOS and
# GOARCH reach the build.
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
  case $out in /*) ;; *) out=$PWD/$out ;; esac
  GOWORK=off GOFLAGS=-mod=readonly GOROOT=$goroot "$goroot/bin/go" -C "$envoy" build -o "$out" github.com/nats-io/nats-server/v2
}

# require_nats_server is the nats-server's part of a run's prerequisites: it sets the caller's
# nats_bin to LEGION_E2E_NATS_BIN, or, when that names none, to the nats-server nats_envoy's go.mod
# links, built into the run's own $work/bin (build_nats_server), refused where that module requires
# another version than nats_version. It fails (exit 1) through the caller's fail when it can put
# none in place or nats_bin names no executable, and notes the server's version through the
# caller's note. It reads the caller's work, nats_envoy and nats_version.
require_nats_server() {
  nats_bin=${LEGION_E2E_NATS_BIN:-}
  # Some proofs need the declared broker before their driver starts.
  case $nats_bin in
    ''|/*) ;;
    *) nats_bin=${TEST_SRCDIR:+$TEST_SRCDIR/}$nats_bin ;;
  esac
  if [ -z "$nats_bin" ]; then
    note "LEGION_E2E_NATS_BIN names none; building nats-server $nats_version into $work/bin"
    nats_bin=$work/bin/nats-server
    build_nats_server "$nats_envoy" "$nats_version" "$nats_bin" ||
      fail "could not build nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
  fi
  [ -x "$nats_bin" ] || fail "no executable nats-server at $nats_bin"
  note "nats-server $("$nats_bin" --version)"
}
