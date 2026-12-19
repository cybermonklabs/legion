# shellcheck shell=bash
# The check of a fixed port against the machine's ephemeral port range, for a proof whose server
# can take neither a held socket (lib/held-port.py) nor port 0 with a report (lib/report-port.sh).
# A port inside that range can be held at any moment by a client socket of the run's own psql,
# curl or connection pool, or by one in TIME_WAIT, and the server's bind then fails with "address
# already in use". A gVisor pod's range is 16000-65535; Linux's default is 32768-60999. Sourced,
# never run: it defines ports_below_ephemeral_range and given_ports_problem and needs nothing of its
# caller's.

# ports_below_ephemeral_range LABEL PORT... succeeds when no PORT lies inside the ephemeral range
# this machine reads from E2E_EPHEMERAL_RANGE_FILE (default /proc/sys/net/ipv4/ip_local_port_range;
# the variable is for this library's test). A PORT inside the range fails it with 1, naming LABEL,
# the port, the range and the file it came from on stderr. A word that is no port fails it with 2.
# A range it cannot read, or a file that holds no two numbers, is said on stderr and checks
# nothing: the run goes on, never reading as checked.
ports_below_ephemeral_range() {
  local _label=$1 _file=${E2E_EPHEMERAL_RANGE_FILE:-/proc/sys/net/ipv4/ip_local_port_range}
  local _low _high _port _inside=()
  shift
  for _port in "$@"; do
    [[ $_port =~ ^[1-9][0-9]{0,4}$ ]] && [ "$_port" -le 65535 ] || {
      echo "$_label: '$_port' is not a port" >&2
      return 2
    }
  done
  if ! [ -r "$_file" ] || ! read -r _low _high _ <"$_file" || ! [[ $_low =~ ^[0-9]+$ && $_high =~ ^[0-9]+$ ]]; then
    echo "$_label: could not read the ephemeral port range from $_file, so ports $* are not checked against it" >&2
    return 0
  fi
  for _port in "$@"; do
    if [ "$_port" -ge "$_low" ] && [ "$_port" -le "$_high" ]; then
      _inside+=("$_port")
    fi
  done
  [ "${#_inside[@]}" -eq 0 ] && return 0
  echo "$_label: port(s) ${_inside[*]} lie inside this machine's ephemeral port range $_low-$_high ($_file), where a client socket can hold them and the bind fails with \"address already in use\"; take ports below $_low (a gVisor pod's range is 16000-65535, Linux's default 32768-60999)" >&2
  return 1
}

# given_ports_problem LABEL PORT... checks the ports a caller gave a run in place of the ones the
# run holds itself, every proof's one check of them: an empty word is a port left unset and is
# skipped; each other must be a port, answered by nothing on 127.0.0.1, below the ephemeral range
# (ports_below_ephemeral_range, which names the range on stderr), and different from the rest. It
# prints the first problem on stdout and fails, or prints nothing and succeeds, so a caller runs
# `problem=$(given_ports_problem LABEL ...) || fail "$problem"` with its own way of failing.
given_ports_problem() {
  local _label=$1 _port
  local -a _given=()
  shift
  for _port in "$@"; do
    [ -n "$_port" ] || continue
    if ! [[ $_port =~ ^[1-9][0-9]{0,4}$ ]] || [ "$_port" -gt 65535 ]; then
      echo "'$_port' is not a port"
      return 1
    fi
    if (exec 3<>"/dev/tcp/127.0.0.1/$_port") 2>/dev/null; then
      echo "something already answers on 127.0.0.1:$_port"
      return 1
    fi
    _given+=("$_port")
  done
  [ "${#_given[@]}" -gt 0 ] || return 0
  if ! ports_below_ephemeral_range "$_label" "${_given[@]}"; then
    echo "a port given to this run lies inside the ephemeral port range (above); leave it unset so the run holds one"
    return 1
  fi
  if [ "$(printf '%s\n' "${_given[@]}" | sort -u | wc -l)" -ne "${#_given[@]}" ]; then
    echo "the ports given must differ (${_given[*]})"
    return 1
  fi
}
