# shellcheck shell=bash disable=SC2034 # the sourcing script reads nats_host
# packages/envoy/scripts/lib/nats-host.sh
#
# The loopback address a NATS server a script starts itself listens on: one of its own, so no
# client of another stack on the same machine reaches it, whatever port it gets. Sourced, never run,
# by the scripts that start a nats-server binary or container on such an address, and by
# e2e-refill.sh, whose supplied natsd (internal/testnats/cmd/natsd) must honor -a and -p: it
# claims here and passes -a at every start, without needing -claim-for. A script that runs natsd
# needs none of this otherwise: given no -a, natsd claims its address and names it on the
# `Listening for client connections on <address>:<port>` line, which the script reads. A script
# that restarts natsd on its old port starts it first with `-claim-for $$`: the script owns the
# claim through the restart and passes the address it read back with -a at every restart.
#
# Why. Two stacks run at once on one development machine, each with a server of its own. While a
# stack restarts its server on its old port, its clients keep dialing that address and port, and
# the other stack's server can be given the port in the gap (nats-server's -p -1, docker's
# 127.0.0.1::4222): the first stack's clients then reach the wrong server, and its own restart
# fails. A server on a loopback address no other stack's server holds is out of their reach.
#
# claim_nats_host BIN_DIR [LOOPBACKHOST] builds internal/testnats/cmd/loopbackhost at every call,
# into a private directory it makes in BIN_DIR, and renames the built binary over any
# BIN_DIR/loopbackhost already there: go build refuses to write over a file that is not an object
# file, such as a script, and a rename within one file system puts the new binary in place whole,
# and only once it is built. It removes that directory whether the build succeeds or fails. Given
# LOOPBACKHOST, a loopbackhost built from this checkout already (a Bazel target's data), it runs
# that one, builds nothing and leaves BIN_DIR alone. Either way it claims an address for this
# script's process ($$), which it sets in nats_host. The claim is a file in
# /tmp/legion-loopback-hosts-<uid> naming this process (internal/testport's Claim), so no other
# script or natsd of this user takes the address while this script runs, and it is free again once
# this process exits, even unreleased. That directory must be this user's own with mode 0700, and a
# claim refuses one that is not, naming it.
# loopbackhost binds port 0 on the address before it prints it, so an address that is not up fails
# here and names itself. On Linux every address of 127.0.0.0/8 is the loopback, and the address is
# one of 127.1.0.1 through 127.254.255.254; elsewhere only 127.0.0.1 is up, and it is 127.0.0.1.
#
# release_nats_host removes this script's claim, for the script's cleanup; it does nothing when
# there is none. The script passes the address to every start of its server (`-a "$nats_host"`,
# `docker run -p "$nats_host::4222"`), and builds every URL from it, never from 127.0.0.1.
#
# Needs go on PATH unless given LOOPBACKHOST. The module is the checkout this file is in.

nats_host=""
nats_host_bin=""

# The locals carry a prefix of their own: a sourcing script's readonly variable of the same name
# (e2e-refill.sh's bin_dir) would refuse a plain `local bin_dir`.
claim_nats_host() {
  local _nats_host_dir=$1 _nats_host_given=${2:-} _nats_host_envoy _nats_host_build
  if [ -n "$_nats_host_given" ]; then
    [ -x "$_nats_host_given" ] && [ ! -d "$_nats_host_given" ] || {
      echo "nats-host.sh: $_nats_host_given is not an executable loopbackhost" >&2
      return 1
    }
    # Absolute, so a bare name runs that file, not a program of PATH, and release_nats_host runs
    # the same file from any directory; physical (realpath), as the -x check resolved it, so a link
    # and its .. lead to the file that check found. The x keeps the name's own trailing newlines
    # from the command substitution.
    nats_host_bin="$(realpath -- "$_nats_host_given" && printf x)" || return 1
    nats_host_bin=${nats_host_bin%$'\n'x}
  else
    _nats_host_envoy="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
    # shellcheck source=.github/scripts/ci-log-guard.sh
    . "$_nats_host_envoy/../../.github/scripts/ci-log-guard.sh" || return 1
    mkdir -p -- "$_nats_host_dir" || return 1
    _nats_host_dir="$(cd -- "$_nats_host_dir" && pwd)" || return 1
    nats_host_bin="$_nats_host_dir/loopbackhost"
    _nats_host_build="$(mktemp -d "$_nats_host_dir/loopbackhost.XXXXXX")" || return 1
    ci_log_guard go -C "$_nats_host_envoy" build -o "$_nats_host_build/loopbackhost" ./internal/testnats/cmd/loopbackhost || {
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
