# shellcheck shell=bash disable=SC2034 # the sourcing script reads nats_host

nats_host=""
nats_host_bin=""

claim_nats_host() {
  local _nats_host_dir=$1 _nats_host_given=${2:-} _nats_host_envoy _nats_host_build
  if [ -n "$_nats_host_given" ]; then
    [ -x "$_nats_host_given" ] && [ ! -d "$_nats_host_given" ] || {
      echo "nats-host.sh: $_nats_host_given is not an executable loopbackhost" >&2
      return 1
    }
    nats_host_bin="$(realpath -- "$_nats_host_given" && printf x)" || return 1
    nats_host_bin=${nats_host_bin%$'\n'x}
  else
    _nats_host_envoy="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
    mkdir -p -- "$_nats_host_dir" || return 1
    _nats_host_dir="$(cd -- "$_nats_host_dir" && pwd)" || return 1
    nats_host_bin="$_nats_host_dir/loopbackhost"
    _nats_host_build="$(mktemp -d "$_nats_host_dir/loopbackhost.XXXXXX")" || return 1
    go -C "$_nats_host_envoy" build -o "$_nats_host_build/loopbackhost" ./internal/testnats/cmd/loopbackhost || {
      echo "nats-host.sh: internal/testnats/cmd/loopbackhost did not build" >&2
      rm -rf -- "$_nats_host_build"
      return 1
    }
    mv -f -- "$_nats_host_build/loopbackhost" "$nats_host_bin" || {
      echo "nats-host.sh: the built loopbackhost did not replace $nats_host_bin" >&2
      rm -rf -- "$_nats_host_build"
      return 1
    }
    rm -rf -- "$_nats_host_build"
  fi
  nats_host=$("$nats_host_bin" -owner "$$") || {
    echo "nats-host.sh: no loopback address could be claimed" >&2
    return 1
  }
}

release_nats_host() {
  [ -n "$nats_host" ] && [ -x "$nats_host_bin" ] || return 0
  "$nats_host_bin" -owner "$$" -release "$nats_host" || true
}
