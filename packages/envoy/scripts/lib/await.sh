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
await_exited() { echo "$AWAIT_SCRIPT: $2 exited during startup (see $3)" >&2; }

# awaiting WHAT [LOG] opens the wait that a stop names, and awaited closes it. await_until does both.
awaiting() {
  AWAITING="$1"
  # shellcheck disable=SC2059 # AWAIT_SEE is a format
  [ $# -lt 2 ] || printf -v AWAITING "%s$AWAIT_SEE" "$1" "$2"
}
awaited() { AWAITING=""; }

# await_until WHAT NAME PID LOG [NAME PID LOG]... -- TEST...
await_until() {
  local what="$1" names=() pids=() logs=() i
  shift
  while [ "$1" != -- ]; do
    names+=("$1") pids+=("$2") logs+=("$3")
    shift 3
  done
  shift
  awaiting "$what" "${logs[0]}"
  until "$@"; do
    for i in "${!pids[@]}"; do
      kill -0 "${pids[i]}" 2>/dev/null && continue
      awaited
      await_exited "$what" "${names[i]}" "${logs[i]}"
      exit 1
    done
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

# answers_healthz URL PID... A PID that is gone fails it: behind a front, another broker can answer.
# Call it once each broker holds its certificate: from then on its one lawful refusal is a Postgres
# that it cannot reach, so any other ends the script.
answers_healthz() {
  local url="$1/healthz" answer pid
  shift
  answer="$(curl -s --max-time 10 -w ' %{http_code}' "$url")" || return 1
  case "$answer" in
    *' 200') ;;
    *'"DATABASE_UNAVAILABLE"'*) return 1 ;;
    *)
      awaited
      echo "$AWAIT_SCRIPT: $url answered ${answer//$'\n'/}" >&2
      exit 1
      ;;
  esac
  for pid in "$@"; do
    kill -0 "$pid" 2>/dev/null || return 1
  done
}

# For an exit trap: names the wait that a stop ended.
await_stop_line() { [ -z "$AWAITING" ] || echo "$AWAIT_SCRIPT: $AWAIT_STOPPED $AWAITING" >&2; }

# await_inner_stop_lines LOG prints the stop lines that dev-airlock.sh and dev-broker.sh left in LOG.
await_inner_stop_lines() { grep -E "^dev-(airlock|broker): $AWAIT_STOPPED " "$1" >&2 || true; }
