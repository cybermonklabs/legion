# shellcheck shell=bash
# The read of the port a process that bound port 0 itself reported in its log: nats-server -p -1,
# a Bun fake, kubectl port-forward :<port>. lib/rig.sh and scripts/e2e/envoy-session-delivery.sh
# source it.
# Sourced, never run: it defines report_port and reported_port, and needs nothing of its caller's.

# report_port LOG PATTERN prints the port a process that bound port 0 itself reported: the digits
# right after the first match of the extended regular expression PATTERN in LOG (nats-server -p -1:
# 'Listening for client connections on [^ ]*:'). grep -m1 stops at the first line that matches,
# but -o prints every match on that line, one per line, so only the first of them is read: on
# `addr=127.0.0.1:41234 peer=127.0.0.1:59999` with the pattern '127\.0\.0\.1:' the port is 41234,
# where the digits after the last non-digit of the whole output would be 59999. It fails while LOG
# holds no such line, so it is also the poll that waits for one.
report_port() {
  local _match
  _match=$(grep -m1 -oE -- "$2[0-9]+" "$1" 2>/dev/null) || return 1
  _match=${_match%%$'\n'*}
  printf '%s\n' "${_match##*[!0-9]}"
}

# reported_port LOG PATTERN VAR assigns VAR the port report_port prints, and fails, leaving VAR as
# it was, while report_port fails. The local's name is one no caller passes: printf -v would
# otherwise assign the local, not the caller's VAR.
reported_port() {
  local _reported_port
  _reported_port=$(report_port "$1" "$2") || return 1
  printf -v "$3" '%s' "$_reported_port"
}
