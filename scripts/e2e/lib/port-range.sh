# shellcheck shell=bash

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
    echo "a port lies inside this machine's ephemeral port range (above)"
    return 1
  fi
  if [ "$(printf '%s\n' "${_given[@]}" | sort -u | wc -l)" -ne "${#_given[@]}" ]; then
    echo "the ports must differ (${_given[*]})"
    return 1
  fi
}
