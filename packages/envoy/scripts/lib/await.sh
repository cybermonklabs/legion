# shellcheck shell=bash

# A script that waits calls await_as as soon as it has sourced this file. A wait has no time limit of
# its own: it ends at its fact, at a watched process's exit, or when the caller stops the script.

AWAITING=""
AWAIT_STOPPED="stopped while waiting for"

# await_as SCRIPT SEE: SCRIPT begins the stop line, and SEE is the printf format that names a log
# after the wait.
await_as() { AWAIT_SCRIPT="$1" AWAIT_SEE="$2"; }

# await_exited WHAT NAME LOG says that the watched process NAME exited while the script waited for
# WHAT. A script may define its own.
await_exited() {
  # shellcheck disable=SC2059 # AWAIT_SEE is the caller's format
  printf "%s: %s exited during startup$AWAIT_SEE\n" "$AWAIT_SCRIPT" "$2" "$3" >&2
}

# awaiting WHAT [LOG] opens the wait that a stop names, and awaited closes it. await_until does both.
awaiting() {
  AWAITING="$1"
  # shellcheck disable=SC2059 # AWAIT_SEE is a format
  [ $# -lt 2 ] || printf -v AWAITING "%s$AWAIT_SEE" "$1" "$2"
}
awaited() { AWAITING=""; }

await_fail() {
  awaited
  echo "$AWAIT_SCRIPT: $*" >&2
  exit 1
}

LOG_MIRROR_PIDS=()

copy_lines() {
  local line
  while IFS= read -r line; do printf '%s\n' "$line" || return; done
  printf '%s' "$line"
}

follow_log() {
  trap '' TERM INT
  while kill -0 "$1" 2>/dev/null; do
    copy_lines || return
    sleep 0.2
  done
  copy_lines
}

mirror_log() {
  follow_log "$1" <"$2" >&2 &
  LOG_MIRROR_PIDS+=("$!")
}

finish_log_mirrors() {
  local pid
  for pid in "${LOG_MIRROR_PIDS[@]+"${LOG_MIRROR_PIDS[@]}"}"; do
    wait "$pid" 2>/dev/null || true
  done
}

# await_until WHAT NAME PID LOG [NAME PID LOG]... -- TEST...
await_until() {
  local what="$1" names=() pids=() logs=() i ready
  shift
  while [ "$1" != -- ]; do
    names+=("$1") pids+=("$2") logs+=("$3")
    shift 3
  done
  shift
  awaiting "$what" "${logs[0]}"
  while :; do
    ready=1
    "$@" && ready=0
    for i in "${!pids[@]}"; do
      kill -0 "${pids[i]}" 2>/dev/null && continue
      awaited
      await_exited "$what" "${names[i]}" "${logs[i]}"
      exit 1
    done
    [ "$ready" != 0 ] || break
    sleep 0.5
  done
  awaited
}

# await WHAT LOG PATTERN PID [PID'S LOG]
await() { await_until "$1" "$1" "$4" "${5:-$2}" -- grep -qsE "$3" "$2"; }

# await_message WHAT LOG MESSAGE PID
await_message() { await_until "$1" "$1" "$4" "$2" -- log_record "$2" message "$3"; }

# log_record LOG KEY VALUE sets LOG_RECORD to the first JSON object in LOG whose KEY is VALUE, and
# fails while there is none. It reads terminated lines only, as `wc -l` counts them.
log_record() {
  LOG_RECORD="$(jq -Rsce --arg key "$2" --arg value "$3" 'first(split("\n")[:-1][] | fromjson? | objects | select(.[$key] == $value))' "$1" 2>/dev/null)"
}

# logged_addr MESSAGE LOG
logged_addr() {
  log_record "$2" message "$1" || return 0
  printf '%s' "$LOG_RECORD" | jq -r '.addr // empty'
}

# answers_healthz URL is used once the brokers hold their certificates. Their one lawful refusal
# here is a Postgres they cannot reach; await_until checks the producers after each answer.
answers_healthz() {
  local url="$1/healthz" answer
  answer="$(curl -s --max-time 10 -w ' %{http_code}' "$url")" || return 1
  case "$answer" in
    *' 200') ;;
    *'"DATABASE_UNAVAILABLE"'*) return 1 ;;
    *) await_fail "$url answered ${answer//$'\n'/}" ;;
  esac
}

# For an exit trap: names the wait that a stop ended.
await_stop_line() { [ -z "$AWAITING" ] || echo "$AWAIT_SCRIPT: $AWAIT_STOPPED $AWAITING" >&2; }

# await_inner_stop_lines LOG prints the stop lines that dev-airlock.sh and dev-broker.sh left in LOG.
await_inner_stop_lines() { grep -E "^dev-(airlock|broker): $AWAIT_STOPPED " "$1" >&2 || true; }

stack_stop() {
  local pid=$1 log=$2
  [ -n "$pid" ] || return 0
  if kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  await_inner_stop_lines "$log"
}
