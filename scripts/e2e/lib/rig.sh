# shellcheck shell=bash disable=SC2154 # the variables below are the caller's (see the header)

real_bin_path() {
  local dest=$1 name target said missing
  shift
  mkdir -p "$dest"
  for name in "$@"; do
    if ! target=$(mise which "$name" 2>"$work/real-bin-path.err"); then
      said=$(<"$work/real-bin-path.err")
      said=${said//$'\n'/; }
      [[ $said == *"mise ERROR $name is not a mise bin."* ]] ||
        fail "real_bin_path: mise which $name failed: ${said:-mise said nothing on stderr}"
      missing=$(mise ls --current --missing 2>"$work/real-bin-path.err") ||
        fail "real_bin_path: mise which $name failed ($said), and mise ls --current --missing, which names the pins mise has not installed, failed: $(<"$work/real-bin-path.err")"
      [ -z "$missing" ] ||
        fail "real_bin_path: mise which $name failed ($said), and mise pins tools it has not installed, any of which may be $name's (mise install installs them): ${missing//$'\n'/; }"
      target=$(first_native "$name") ||
        fail "real_bin_path: mise which $name failed, as mise pins no $name ($said), and $target"
    fi
    ln -sfn "$target" "$dest/$name"
  done
  printf '%s\n' "$dest"
}

legion_path() {
  printf '%s\n' "$1/bin:${2-$PATH}"
}

pinned_bun() {
  local pin found err said lines version path
  [ -f "$root/.bun-version" ] || fail "$root holds no .bun-version, which names the Bun release to run on"
  pin=$(tr -d '[:space:]' <"$root/.bun-version")
  found=$(command -v bun) || fail "no bun on PATH: put the Bun $root/.bun-version pins, $pin, first on PATH"
  err=$(mktemp "$work/bun-stderr.XXXXXX") || fail "cannot make a scratch file under $work to keep bun's stderr in"
  said=$(bun -e 'console.log(Bun.version + "\n" + process.execPath)' 2>"$err") || {
    said=$(<"$err")
    rm -f -- "$err"
    fail "the bun first on PATH ($found) could not run to name its release and the binary it runs: $said"
  }
  rm -f -- "$err"
  mapfile -t lines <<<"$said"
  version=${lines[0]:-} path=${lines[1]:-}
  [ "$version" = "$pin" ] ||
    fail "refusing to run under Bun ${version:-<no release>}: $root/.bun-version pins $pin, and $1. Put the pinned Bun first on PATH ($found is the one found)"
  [[ $path == /* && -x $path ]] ||
    fail "the bun first on PATH ($found) named ${path:-no path} as the binary it runs, which is no absolute executable"
  printf '%s\n' "$path"
}

# A Docker failure inside a command substitution cannot set until_true_stop in this shell.
until_true() {
  local limit=$1 what=$2 polls=0 began=$SECONDS beat=$SECONDS last=0 succeeded=0
  local reason_dir=${rig_docker_reason_dir:-} wait_dir= abort_note=
  local -x rig_docker_registration_file= rig_docker_poll_id= rig_docker_poll_result_file= rig_docker_registration_error_fd=
  if [ -z "$reason_dir" ] && [ "${rig_backend:-}" = docker ]; then
    reason_dir=${work:-${TMPDIR:-/tmp}}
  fi
  shift 2
  until_true_stop=
  if [ -n "$reason_dir" ]; then
    wait_dir=$(mktemp -d "$reason_dir/rig-docker-wait.XXXXXXXX") || {
      fail "could not create a Docker journal before waiting for $what"
      return 1
    }
  fi
  note "waiting up to ${limit}s for $what"
  while :; do
    if ((SECONDS - began >= limit)); then
      last=1
    elif [ -s "$evidence/pane-endpoint-violation.txt" ]; then
      abort_note="ABORT: $(cat "$evidence/pane-endpoint-violation.txt")"
      break
    fi
    polls=$((polls + 1))
    if [ -n "$wait_dir" ]; then
      rig_docker_poll_id=p.${wait_dir##*.}.$polls
      rig_docker_registration_file=$wait_dir/register.$polls
      rig_docker_poll_result_file=$wait_dir/results.$polls
      # Keep the failure pipe private to this poll even if a child outlives it.
      if ! { : >"$rig_docker_registration_file" && : >"$rig_docker_poll_result_file" &&
        exec {rig_docker_registration_error_fd}<> <(:); }; then
        until_true_stop="could not open the Docker poll context"
        break
      fi
    fi
    if "$@" >/dev/null 2>&1; then succeeded=1; fi
    if [ -n "$wait_dir" ]; then
      if ! mv -T -- "$rig_docker_registration_file" "$wait_dir/registered"; then
        until_true_stop="could not close the Docker call registrations"
        succeeded=0
        break
      fi
      if docker_call_poll_failure "$rig_docker_poll_result_file" "$wait_dir/registered" "$rig_docker_poll_id"; then
        succeeded=0
        break
      fi
      exec {rig_docker_registration_error_fd}>&-
      rig_docker_registration_error_fd=
      rm -f -- "$rig_docker_poll_result_file"
    fi
    if ((succeeded)); then break; fi
    if [ -n "$until_true_stop" ] || ((last)); then break; fi
    if ((SECONDS - beat >= 60)); then
      beat=$SECONDS
      note "still waiting for $what: poll $polls, $((SECONDS - began))s of ${limit}s"
    fi
    sleep 0.5
  done
  if [ -n "$wait_dir" ]; then
    if [ -n "$rig_docker_registration_error_fd" ]; then exec {rig_docker_registration_error_fd}>&-; fi
    rm -rf -- "$wait_dir"
  fi
  if [ -n "$abort_note" ]; then
    fail "$abort_note"
    return 1
  fi
  if ((succeeded)); then return 0; fi
  if [ -n "$until_true_stop" ]; then
    fail "stopped waiting for $what after $polls polls: $until_true_stop"
    return 1
  fi
  if [ -n "$timeout_hook" ]; then "$timeout_hook" || true; fi
  fail "timed out after ${limit}s ($polls polls) waiting for $what"
}

# This file's own directory, read without a fork: every command substitution here runs at each
# source, and on a loaded host each fork can take seconds.
case ${BASH_SOURCE[0]} in */*) rig_lib_dir=${BASH_SOURCE[0]%/*} ;; *) rig_lib_dir=. ;; esac

# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$rig_lib_dir/loopback-dsn.sh"


# shellcheck source-path=SCRIPTDIR source=port-file.sh
. "$rig_lib_dir/port-file.sh"

exec_env_read=
read_exec_env() {
  [ -z "$exec_env_read" ] || return 0
  local lib=$root/packages/envoy/scripts/lib/exec-env.sh
  if [ ! -r "$lib" ]; then
    fail "a start with settings needs $lib, which this tree does not hold"
    return 1
  fi
  # shellcheck source-path=SCRIPTDIR source=../../../packages/envoy/scripts/lib/exec-env.sh
  . "$lib" || return
  exec_env_read=yes
}

start_with_settings() {
  local _name=$1
  shift
  read_exec_env || return
  start_process "$_name" exec_with_env "$@"
}

setting_flags() {
  local _setting
  setting_flags=()
  for _setting in "$@"; do setting_flags+=(--setting "$_setting"); done
}

await_port_file() {
  local _name=$1 _file=$2 _var=$3 _pid_var _status=0
  _pid_var=${_name}_pid
  read_port_file "$_file" "${!_pid_var}" "$_var" || _status=$?
  case $_status in
    0) ;;
    1) fail "$_name exited before it held a port; see $evidence/logs/$_name.log" ;;
    *) fail "timed out after ${port_file_seconds}s waiting for $_name to hold a port" ;;
  esac
}

start_held() {
  _held_exec start_held "$1" "$3" --port-file "$work/$1.port" "${@:4}" || return
  await_port_file "$1" "$work/$1.port" "$2"
}

_held_exec() {
  local _caller=$1 _name=$2 _fd_env=$3 _flag=$4 _value=$5 _options=() _settings=() passed=()
  local _run=(python3) _python
  shift 5
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    if [ "$1" = --setting ]; then
      [ $# -gt 1 ] || fail "$_caller $_name: --setting takes K=V"
      read_exec_env || return
      exec_env_entry "$2" ||
        fail "$_caller $_name: setting $((${#_settings[@]} + 1)) is no K=V whose K is a variable's name (not shown: a setting may hold a secret)"
      _settings+=("$2")
      passed+=(--pass "${2%%=*}")
      shift 2
      continue
    fi
    _options+=("$1")
    shift
  done
  [ $# -gt 1 ] || fail "$_caller $_name: no command after --"
  shift
  [ "$_flag" != --port-file ] || rm -f "$_value"
  if [ "${#_settings[@]}" -gt 0 ]; then
    if ! _python=$(python3 -I -c 'import sys; print(sys.executable)') || [[ $_python != /* ]]; then
      fail "$_caller $_name: held-port.py runs under python3, and python3 on this shell's PATH named no interpreter by its absolute path (sys.executable): ${_python:-it printed nothing}"
    fi
    _run=(exec_with_env "${_settings[@]}" -- "$_python")
  fi
  start_process "$_name" "${_run[@]}" "$root/scripts/e2e/lib/held-port.py" exec "$_flag" "$_value" \
    --fd-env "$_fd_env" "${_options[@]}" "${passed[@]}" -- "$@"
}

declare -gA rig_keeper_socket=()
keep_port() {
  local _name=$1 _port_var=$2 _dir
  _dir=$(mktemp -d /tmp/rig-keep.XXXXXX) || fail "keep_port: no directory under /tmp for $_name's socket"
  rig_keeper_socket[$_name]=$_dir/socket
  rm -f "$work/$_name.port"
  start_process "$_name" python3 "$root/scripts/e2e/lib/held-port.py" keep --port-file "$work/$_name.port" \
    --socket "$_dir/socket" --remove-socket-dir
  await_port_file "$_name" "$work/$_name.port" "$_port_var"
}

start_kept() {
  [ -n "${rig_keeper_socket[$2]:-}" ] || fail "start_kept $1: no keeper named $2 (keep_port $2 first)"
  _held_exec start_kept "$1" "$3" --from "${rig_keeper_socket[$2]}" "${@:4}"
}

# shellcheck source-path=SCRIPTDIR source=report-port.sh
. "$rig_lib_dir/report-port.sh"

read_entry_fields() {
  [ -z "${entry_fields:-}" ] || return 0
  [ -r "$root/packages/dispatch/e2e/acceptance/dispatch-lines.jq" ] ||
    fail "a read of Dispatch's log needs $root/packages/dispatch/e2e/acceptance/dispatch-lines.jq, which this tree does not hold"
  entry_fields=$(<"$root/packages/dispatch/e2e/acceptance/dispatch-lines.jq")
}

dispatch_listening_port() {
  local _port
  read_entry_fields
  _port=$(jq -Rrn "$entry_fields"'first(inputs | line_fields | select(.message == "dispatch: listening")
    | .addr | strings | capture("^127\\.0\\.0\\.1:(?<port>[0-9]+)$").port) // empty' "$1") || return 1
  [ -n "$_port" ] || return 1
  printf '%s\n' "$_port"
}

dispatch_log_lines() {
  _dispatch_log_fields "$1" "message=$2" "${@:3}"
}

dispatch_log_level_lines() {
  _dispatch_log_fields "$1" "severity=$2" "${@:3}"
}

_dispatch_log_fields() {
  local _log=$1
  shift
  read_entry_fields
  # shellcheck disable=SC2016 # the jq program names jq variables, not shell ones
  jq -Rr "$entry_fields"'[$ARGS.positional[] | capture("^(?<key>[^=]+)=(?<value>.*)$")] as $want
    | . as $line
    | json_line_fields as $fields
    | select(all($want[]; ($fields[.key] | if type == "string" then . else tojson end) == .value))
    | $line' "$_log" --args "$@"
}
report_address() {
  local _match
  _match=$(grep -m1 -oE -- "$2[^ ]+:[0-9]+" "$1" 2>/dev/null) || return 1
  _match=${_match%%$'\n'*}
  printf '%s\n' "${_match##* }"
}

port_answers() {
  (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
}

listening_holders() {
  local proc=${proc_root:-/proc} inodes err status=0 complaint holder order loopback listing
  local host=${2-127.0.0.1} o1 o2 o3 o4
  local -a holders=() entries=()
  IFS=. read -r o1 o2 o3 o4 <<<"$host"
  if [[ ! "$host" =~ ^127\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$ ]] ||
    ((10#$o2 > 255 || 10#$o3 > 255 || 10#$o4 > 255)); then
    echo "listening_holders: '$host' is not a loopback IPv4 address with decimal octets in 0..255" >&2
    return 2
  fi
  [ -r /proc/net/tcp ] || {
    echo "listening_holders: /proc/net/tcp cannot be read, so the socket listening on $host:$1 was not looked for" >&2
    return 2
  }
  order=$(printf '\1\0' | od -An -tx2)
  case "$order" in
    *0001*) loopback=$(printf '%02X%02X%02X%02X' "$((10#$o4))" "$((10#$o3))" "$((10#$o2))" "$((10#$o1))") ;;
    *0100*) loopback=$(printf '%02X%02X%02X%02X' "$((10#$o1))" "$((10#$o2))" "$((10#$o3))" "$((10#$o4))") ;;
    *)
      echo "listening_holders: od read the bytes 01 00 as '$order', not this host's byte order, so the socket listening on $host:$1 was not looked for" >&2
      return 2
      ;;
  esac
  inodes=$(awk -v address="$loopback:$(printf '%04X' "$1")" \
    '$4 == "0A" && $2 == address { print $10 }' /proc/net/tcp) || {
    echo "listening_holders: awk could not read /proc/net/tcp, so the socket listening on $host:$1 was not looked for" >&2
    return 2
  }
  case "$inodes" in
    '' | *[!0-9]*)
      echo "listening_holders: $(wc -w <<<"$inodes") sockets listen on $host:$1, not one" >&2
      return 1
      ;;
  esac
  entries=("$proc"/[0-9]*/fd)
  [ -e "${entries[0]}" ] || {
    echo "listening_holders: $proc lists no process's fd directory, so the holders of port $1 were not read" >&2
    return 2
  }
  err=$(mktemp "${TMPDIR:-/tmp}/listening-holders.XXXXXX") || {
    echo "listening_holders: no file to keep find's complaints in, so $proc was not read" >&2
    return 2
  }
  # shellcheck disable=SC2185 # find reads its paths from stdin (-files0-from -), not from argv
  listing=$(printf '%s\0' "${entries[@]}" | uniq -z | LC_ALL=C find -files0-from - -maxdepth 1 -lname "socket:\\[$inodes\\]" 2>"$err" || exit "$?") || status=$?
  [ -z "$listing" ] || mapfile -t holders <<<"$listing"
  complaint=
  [ "$status" = 0 ] || complaint=$(proc_walk_complaint "$err" "$proc") || complaint=
  [ "$status" -le 1 ] || complaint=${complaint:-"find ended with status $status and printed nothing"}
  rm -f -- "$err"
  if [ -n "$complaint" ]; then
    printf 'listening_holders: find exited %s reading %s: %s\n' "$status" "$proc" "$complaint" >&2
    return 2
  fi
  for holder in ${holders[@]+"${holders[@]}"}; do
    holder=${holder#"$proc"/}
    printf '%s\n' "${holder%%/*}"
  done | sort -un
}

held_only_by() {
  local port=$1 holders want pid
  shift
  holders=$(listening_holders "$port") || return
  want=$(printf '%s\n' "$@" | sort -un)
  [ "$holders" != "$want" ] || return 0
  echo "the socket listening on 127.0.0.1:$port is held by:" >&2
  for pid in $holders; do echo "  $pid $(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)" >&2; done
  echo "and should be held by $(tr '\n' ' ' <<<"$want")alone" >&2
  return 1
}

await_start() {
  local name=$1 pid=$2 limit=$3 what=$4 i
  shift 4
  for ((i = 0; i < limit * 2; i++)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    kill -0 "$pid" 2>/dev/null || fail "$what: the process exited; see $evidence/logs/$name.log"
    sleep 0.5
  done
  fail "timed out after ${limit}s waiting for $what"
}

start_process() {
  local name=$1
  shift
  set -m
  "$@" </dev/null >>"$evidence/logs/$name.log" 2>&1 &
  printf -v "${name}_pid" '%s' "$!"
  set +m
  record_start "$!" || started_at[$!]=gone
}

daemon_needs_serve() {
  local program=$1 dir=$2
  mkdir -p "$dir"
  start_process daemon_needs "$program" -dir "$dir" "${@:3}"
  await_start daemon_needs "$daemon_needs_pid" 60 "the services that a daemon needs" test -e "$dir/ready"
  daemon_needs_environment=(
    AGENT_SECRETS_URL="$(daemon_needs_value "$dir" AGENT_SECRETS_URL)"
    AGENT_SECRETS_MACHINE_IDENTITY="$(daemon_needs_value "$dir" AGENT_SECRETS_MACHINE_IDENTITY)"
    AGENT_SECRETS_MACHINE_TOKEN_FILE="$(daemon_needs_value "$dir" AGENT_SECRETS_MACHINE_TOKEN_FILE)"
    HTTPS_PROXY="$(daemon_needs_value "$dir" HTTPS_PROXY)"
    NO_PROXY="$(daemon_needs_value "$dir" NO_PROXY)"
    SSL_CERT_FILE="$(daemon_needs_value "$dir" SSL_CERT_FILE)"
  )
}

daemon_needs_value() { awk -v wanted="$2" 'index($0, wanted "=") == 1 { print substr($0, length(wanted) + 2) }' "$1/environment"; }

start_event_bus() {
  local log=$evidence/logs/nats.log bus_address
  start_process nats "$1" -envoy-stream -p -1 -store_dir "$2"
  await_start nats "$nats_pid" 60 "natsd to provision ENVOY_NOTIFICATIONS" \
    grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$log"
  bus_address=$(report_address "$log" 'Listening for client connections on ') ||
    fail "natsd logged no client address; see $log"
  nats_url=nats://$bus_address
}

provision_fixture_buckets() {
  if [ -n "${3:-}" ]; then
    "$1" -url "$2" "${@:4}" >"$3" 2>&1 || fail "fixturebuckets could not provision $2 with the operator-managed buckets; see $3"
  else
    "$1" -url "$2" "${@:4}" >/dev/null || fail "fixturebuckets could not provision $2 with the operator-managed buckets"
  fi
}

# shellcheck source-path=SCRIPTDIR source-path=SCRIPTDIR/lib source=process-tree.sh
. "$rig_lib_dir/process-tree.sh"
unset rig_lib_dir
