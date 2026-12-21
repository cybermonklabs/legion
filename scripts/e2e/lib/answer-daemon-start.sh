# shellcheck shell=bash
# Source rig.sh first for process identity and reaping. The caller supplies the private daemon
# command; the starter records its process in daemon_pid without sourcing answer-loop.sh.
answer_daemon_start() {
  local log=$1 health=$2 began=$SECONDS
  start_grouped daemon_pid "$log" "${@:3}"
  until curl -fsS --max-time 5 "$health" >/dev/null 2>&1; do
    if [ "$(proc_start "$daemon_pid")" != "${started_at[$daemon_pid]:-}" ]; then
      printf 'the answer daemon exited at boot; see %s\n' "$log" >&2
      return 1
    fi
    if ((SECONDS - began >= 300)); then
      printf 'the answer daemon did not answer its health check in 300 s; see %s\n' "$log" >&2
      return 1
    fi
    sleep 0.5
  done
  [ "$(proc_start "$daemon_pid")" = "${started_at[$daemon_pid]:-}" ]
}
