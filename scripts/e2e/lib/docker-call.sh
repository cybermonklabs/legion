# shellcheck shell=bash

docker_call_program=${BASH_SOURCE[0]%/*}/docker-call.py

docker_call_require_python() {
  command -v python3 >/dev/null && [ -r "$docker_call_program" ] && return 0
  printf 'bounded call: python3 and %s are required\n' "$docker_call_program" >&2
  return 127
}

docker_call_signal() {
  # Bash may run the handler before the runner has started or while wait is returning.
  signals=$((signals + 1))
  if [ -z "$received" ]; then
    received=$1
    printf '%s\n' "$received" >"$control/signal"
  fi
}

docker_call() {
  local seconds=$1 deadline_message=$2 control input pid status=0 before sig saved received='' signals=0
  local -A dispositions
  shift 2
  docker_call_reason=
  docker_call_require_python || return $?
  control=$(mktemp -d "${TMPDIR:-/tmp}/legion-call.XXXXXXXX") || return 125
  if ! { exec {input}<&0; } 2>/dev/null; then
    exec {input}</dev/null || { rmdir -- "$control"; return 125; }
  fi
  for sig in HUP INT TERM; do
    saved=$(trap -p "$sig")
    dispositions[$sig]=$saved
    case $saved in
      "trap -- '' SIG$sig") printf '%s\n' "$sig" >>"$control/ignored" ;;
      *) trap "docker_call_signal $sig" "$sig" ;;
    esac
  done
  python3 "$docker_call_program" "$seconds" "$control" "$deadline_message" "$@" <&"$input" {input}<&- &
  pid=$!
  exec {input}<&-
  # An interrupted wait returns before the runner has stopped the client. The redirection hides
  # only Bash's report if the runner itself was killed, not diagnostics from the runner.
  while :; do
    before=$signals
    status=0
    { wait "$pid" || status=$?; } 2>/dev/null
    [ "$before" != "$signals" ] || break
  done
  if [ -r "$control/result" ]; then
    IFS= read -r docker_call_reason <"$control/result"
  elif (( status >= 128 )); then
    printf 'bounded call: runner exited without reporting child cleanup\n' >&2 || true
  fi
  for sig in HUP INT TERM; do
    saved=${dispositions[$sig]}
    if [ -n "$saved" ]; then eval "$saved"; else trap -- - "$sig"; fi
  done
  rm -f -- "$control/result" "$control/signal" "$control/ignored"
  rmdir -- "$control"
  if [ -n "$received" ]; then
    case $received in HUP) status=129 ;; INT) status=130 ;; TERM) status=143 ;; esac
    kill -s "$received" "$BASHPID"
  fi
  return "$status"
}

docker_call_publish() {
  local seconds=$1 call=$2 status=$3 reason_file=${rig_docker_reason_file:-} own_file=
  rig_docker_reason=$4
  case "$rig_docker_reason:$status" in
    deadline:* | interrupt:* | delivery:* | launch:* | :[1-9]*) ;;
    *) return 0 ;;
  esac
  if [ -z "$reason_file" ]; then
    reason_file=$(mktemp "${rig_docker_reason_dir:-${work:-${TMPDIR:-/tmp}}}/rig-docker-call.XXXXXXXX") || return 1
    own_file=$reason_file
  fi
  printf 'docker %s: %s (status %s, bound %s s)\n' "$call" "${rig_docker_reason:-unreported}" "$status" "$seconds" >>"$reason_file"
  [ -z "$own_file" ] || rm -f -- "$own_file"
}
