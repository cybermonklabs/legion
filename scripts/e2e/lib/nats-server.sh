# shellcheck shell=bash

nats_server_stamp() {
  if [ -f "$1/scripts/nats-server-stamp.sh" ]; then
    "$1/scripts/nats-server-stamp.sh" "${@:2}"
  elif [ "$#" -gt 1 ]; then
    printf '%s\n' "-ldflags=${*:2}"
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
  GOWORK=off GOFLAGS=-mod=readonly GOROOT=$goroot "$goroot/bin/go" -C "$envoy" build $(nats_server_stamp "$envoy") -o "$out" github.com/nats-io/nats-server/v2
}

require_nats_server() {
  nats_bin=${LEGION_E2E_NATS_BIN:-}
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
