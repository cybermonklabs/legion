#!/usr/bin/env bash
# ready-sample.sh: the head's real Dispatch without ENVOY_MACHINE_ID, on a stream that allows batches.
# It must start, say so, and send one event at a time; then processes with the variable, and with it
# and a window of 1, take over. Last: an empty value, a malformed one, config check and migrate.
set -uo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); R=$N/real; F=$N/clone; H=$(git -C "$F" rev-parse HEAD); TOOL=$R/zzstreamtool
log() { echo "== $(date -u +%T) $*"; }
mkdir -p "$R/bin"; export GOFLAGS=-p=2 GOMEMLIMIT=3GiB GOWORK=off
if [ "$(cat "$R/bin/.head" 2>/dev/null)" != "$H" ]; then
  log "build at $H"
  (cd "$F/packages/envoy" && go build -o "$R/bin/" ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dispatch ./cmd/listener ./cmd/cipher ./cmd/cipher-helper ./internal/testnats/cmd/natsd ./cmd/natsprobe ./internal/testnats/cmd/fixturebuckets) || exit 1
  mv "$R/bin/cipherd" "$R/bin/broker"; mv "$R/bin/cipher" "$R/bin/agent-secrets"; mv "$R/bin/cipher-helper" "$R/bin/agent-secrets-helper"
  mkdir -p "$F/packages/envoy/internal/zzst" && cp "$N/prior/tester-scratch/r3/scripts/zzstreamtool-main.go" "$F/packages/envoy/internal/zzst/main.go"
  (cd "$F/packages/envoy" && go build -o "$TOOL" ./internal/zzst); rm -rf "$F/packages/envoy/internal/zzst"; echo "$H" >"$R/bin/.head"
fi
OUT=$R/devstack.out; : >"$OUT"
setsid "$F/packages/envoy/scripts/dev-stack.sh" --binaries "$R/bin" >"$OUT" 2>&1 & STACK=$!
PIDS=()
cleanup() { for p in "${PIDS[@]}"; do kill -CONT "$p" 2>/dev/null; kill -KILL "$p" 2>/dev/null; done; [ -n "${LOCKER_IN:-}" ] && exec 7>&-; kill -TERM "${DEV_STACK_PID:-$STACK}" 2>/dev/null; wait "$STACK" 2>/dev/null; }
trap cleanup EXIT
for _ in $(seq 1 240); do grep -q 'dev-stack: ready\.' "$OUT" && break; kill -0 $STACK 2>/dev/null || break; sleep 1; done
grep -q 'dev-stack: ready\.' "$OUT" || { log "dev-stack did not get ready"; tail -40 "$OUT"; exit 1; }
eval "$(grep -E '^\s*export (DISPATCH_URL|DISPATCH_TOKEN|NATS_URLS|DEV_STACK_DIR|DEV_STACK_PID|ENVOY_URL)=' "$OUT" | sed 's/^\s*//')"
BIN_DIR=$(grep -oE 'binaries: +[^ ]+' "$OUT" | awk '{print $2}'); FIRST=$(pgrep -f -- "$BIN_DIR/dispatch\$" | head -1)
DBURL=$(tr '\0' '\n' <"/proc/$FIRST/environ" | sed -n 's/^DATABASE_URL=//p')
mapfile -t ENV2 < <(tr '\0' '\n' <"/proc/$FIRST/environ" | grep -vE '^(DISPATCH_LISTEN_FD|ENVOY_MACHINE_ID|DISPATCH_PORT|DATABASE_URL|DISPATCH_SERVER_URL)=')
NAME=tester_rule_$$; DB=$(python3 -c 'import sys,urllib.parse as u;p=u.urlsplit(sys.argv[1]);print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$DBURL" "$NAME")
psql "$DBURL" -Atqc "create database $NAME" || exit 1
q() { psql "$DB" -Atq -v ON_ERROR_STOP=1 -c "$1"; }
start() { # name [NAME=VALUE...] -> PID_<name>, URL_<name>; ENVOY_MACHINE_ID is set only where given
  local who=$1 port; shift; port=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
  set -m; env -i "${ENV2[@]}" DISPATCH_SERVER_URL="http://127.0.0.1:$port" DATABASE_URL="$DB" DISPATCH_DEV_SIGNIN_SHARED_KEY=tester-rule-shared DISPATCH_PORT="$port" "$@" "$R/bin/dispatch" >"$R/$who.log" 2>&1 &
  PIDS+=($!); set +m; declare -g "PID_$who=$!" "URL_$who=http://127.0.0.1:$port"
  for _ in $(seq 1 1200); do curl -sS -o /dev/null -m 1 "http://127.0.0.1:$port/livez" 2>/dev/null && return 0; kill -0 "${PIDS[-1]}" 2>/dev/null || { echo "$who exited"; return 1; }; sleep 0.1; done; }
metrics() { curl -sS -m 5 "$1/metrics" | awk '/^envoy_dispatch_outbox_windows_total/{gsub(/.*outcome="|"}/," ");w=w" "$1"="$2} /^envoy_dispatch_outbox_send_seconds_count/{c=$2} END{print "windows["w" ] acknowledged_sends="c+0}'; }
commit() { # count label: one transaction of count events copied from the lane's template
  q "insert into events ($COLS) select $PICK from events t, generate_series(1,$1) g where t.id=$TEMPLATE; select pg_notify(c, '') from unnest(array['dispatch_events']) c" >/dev/null && echo "committed $1 events in one transaction ($2)"; }
stream() { "$TOOL" dump "notifications.dispatch.issue.>" | grep -F "$ISSUE." >"$R/dump.txt"; echo "stream: $(wc -l <"$R/dump.txt") messages, $(awk '{print $2,$3}' "$R/dump.txt" | sort | uniq -d | wc -l) (subject, event) pairs twice, event ids ascending: $(awk '{print $3}' "$R/dump.txt" | sort -n -c 2>/dev/null && echo yes || echo NO); unpublished: $(q 'select count(*) from events where published_at is null')"; }
wait_stream() { for _ in $(seq 1 100); do "$TOOL" dump "notifications.dispatch.issue.>" | grep -F "$ISSUE." >"$R/w.txt"; [ "$(wc -l <"$R/w.txt")" -ge "$1" ] && return 0; sleep 0.2; done; echo "GAVE UP waiting for $1 messages"; return 1; }
block() { q "create or replace function zz_mark() returns trigger language plpgsql as \$\$ begin perform pg_advisory_xact_lock(918273); return new; end \$\$; drop trigger if exists zz_mark on events; create trigger zz_mark before update of published_at on events for each row when (old.published_at is null and new.published_at is not null) execute function zz_mark()"
  rm -f "$R/lk"; mkfifo "$R/lk"; psql "$DB" -Atq <"$R/lk" >"$R/lk.out" 2>&1 & exec 7>"$R/lk"; LOCKER_IN=1; echo 'begin; select pg_advisory_xact_lock(918273);' >&7; sleep 1; }
unblock() { # $1=drop: end the waiting records first
  [ "${1:-}" = drop ] && q "select count(pg_terminate_backend(pid,5000)) from pg_stat_activity where datname=current_database() and wait_event_type='Lock' and wait_event='advisory'" | sed 's/^/waiting records ended: /'
  echo 'commit;' >&7; exec 7>&-; LOCKER_IN=; q 'drop trigger zz_mark on events'; }
took() { grep -c 'took the publisher hold' "$R/$1.log"; }
log "at $H: /readyz sampled from the first answer of /livez, on a fresh database each time"
for round in 1 2; do
  [ $round = 2 ] && { psql "$DBURL" -Atqc "create database ${NAME}_b"; DB=$(python3 -c 'import sys,urllib.parse as u;p=u.urlsplit(sys.argv[1]);print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$DBURL" "${NAME}_b"); }
  start "r$round" || exit 1; u="URL_r$round"; p="PID_r$round"
  for _ in $(seq 1 80); do echo "$(curl -sS -m 3 -o "$R/rz.json" -w '%{http_code}' "${!u}/readyz") $(cat "$R/rz.json" | tr -d '\n') healthz $(curl -sS -m 3 -o /dev/null -w '%{http_code}' "${!u}/healthz")"; sleep 0.1; done | uniq -c
  kill -TERM "${!p}"; wait "${!p}" 2>/dev/null
done
psql "$DBURL" -Atqc "drop database $NAME" ; psql "$DBURL" -Atqc "drop database ${NAME}_b"; log done
