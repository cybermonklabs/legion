# shellcheck shell=bash
# The caller supplies the real daemon command and its private fixture configuration. Source rig.sh
# first for process identity and reaping; this file does not read or source answer-loop.sh.
answer_daemon_start() {
  local _answer_pid_var=$1 log=$2 health=$3 began=$SECONDS _answer_pid
  start_grouped "$_answer_pid_var" "$log" "${@:4}"
  _answer_pid=${!_answer_pid_var}
  until curl -fsS --max-time 5 "$health" >/dev/null 2>&1; do
    if [ "$(proc_start "$_answer_pid")" != "${started_at[$_answer_pid]:-}" ]; then
      printf 'the answer daemon exited at boot; see %s\n' "$log" >&2
      return 1
    fi
    if ((SECONDS - began >= 300)); then
      printf 'the answer daemon did not answer its health check in 300 s; see %s\n' "$log" >&2
      return 1
    fi
    sleep 0.5
  done
  [ "$(proc_start "$_answer_pid")" = "${started_at[$_answer_pid]:-}" ]
}
