#!/usr/bin/env bash
# Private bus fixture for force-start.sh. Run only in the remote build Job.
# Usage: bash scripts/e2e/force-start-nats.sh start|restart|stop <state> <nats-server>
# <nats-server> is a nats-server binary, which force-start.sh has checked is 2.15.3 or later.
# It runs with JetStream on, listening on 127.0.0.1 alone.
# Every restart keeps the same JetStream store, client port and monitoring port.
# State holds no credentials. The caller removes only its own mktemp directory.
set -u
operation=${1:?operation required}
state=${2:?private state directory required}
given=${3:?nats-server binary required}
fail() { printf '%s\n' "Force start NATS fixture: $*" >&2; exit 1; }
# The PID check below reads /proc/<pid>/exe, which names the file a symlink leads to.
binary=$(readlink -e -- "$given") || fail "no nats-server at $given"
mkdir -p "$state/store" || exit 1
stop_bus() {
  [ -f "$state/pid" ] || return 0
  read -r pid < "$state/pid"
  if ! kill -0 "$pid" 2>/dev/null; then return 0; fi
  actual=$(readlink "/proc/$pid/exe") || return 0
  [ "$actual" = "$binary" ] || fail "refusing to signal a PID that no longer runs this fixture"
  kill -TERM "$pid" || return 1
  until ! kill -0 "$pid" 2>/dev/null; do
    # An orphaned child can remain a zombie until the Job's init reaps it.
    read -r _ _ status _ < "/proc/$pid/stat" 2>/dev/null || break
    [ "$status" = Z ] && break
    sleep 0.1
  done
}
case "$operation" in
  stop) stop_bus; exit $? ;;
  restart) stop_bus || exit 1 ;;
  start) [ ! -f "$state/pid" ] || fail "state was already started" ;;
  *) fail "unknown operation" ;;
esac
client=-1
monitor=-1
if [ -f "$state/client-port" ]; then read -r client < "$state/client-port"; fi
if [ -f "$state/monitor-port" ]; then read -r monitor < "$state/monitor-port"; fi
# Empty the log before the server starts, so the loop below never reads a missing file or a
# restarted server's previous lines, which name the same ports.
: > "$state/server.log" || exit 1
"$binary" -js -a 127.0.0.1 -p "$client" -m "$monitor" -sd "$state/store" >> "$state/server.log" 2>&1 &
pid=$!
printf '%s\n' "$pid" > "$state/pid"
ends=$((SECONDS + 60))
while [ "$SECONDS" -lt "$ends" ]; do
  found_client=''
  found_monitor=''
  while IFS= read -r line; do
    if [[ "$line" =~ Listening\ for\ client\ connections\ on\ 127\.0\.0\.1:([0-9]+) ]]; then found_client=${BASH_REMATCH[1]}; fi
    if [[ "$line" =~ Starting\ http\ monitor\ on\ .*:([0-9]+) ]]; then found_monitor=${BASH_REMATCH[1]}; fi
  done < "$state/server.log"
  if [ -n "$found_client" ] && [ -n "$found_monitor" ]; then
    printf '%s\n' "$found_client" > "$state/client-port"
    printf '%s\n' "$found_monitor" > "$state/monitor-port"
    printf 'nats://127.0.0.1:%s\nhttp://127.0.0.1:%s\n' "$found_client" "$found_monitor"
    exit 0
  fi
  kill -0 "$pid" 2>/dev/null || fail "server exited before readiness; inspect its private server.log"
  sleep 0.1
done
fail "server did not publish both loopback listener addresses"
