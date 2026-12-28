#!/usr/bin/env bash
# drive-roles.sh: Dispatch's roles and the outbox, on real programs: all roles in one process; then an api process, a worker and a rooms process apart, each with ENVOY_MACHINE_ID. Only the worker may open the outbox's connection and send; the others stay ready without it.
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
log "at $H"; "$TOOL" set-batched true; "$TOOL" show
settled() { for _ in $(seq 1 150); do [ "$(took $1)" -ge 1 ] && break; sleep 0.2; done; drained; sleep 0.5; echo "$1 took the hold $(took $1) time(s) and is at rest before the commit"; }
drained() { for _ in $(seq 1 200); do [ "$(q 'select count(*) from events where published_at is null')" = 0 ] && return; sleep 0.1; done; echo "NOT drained: $(q 'select count(*) from events where published_at is null') left"; }
stoppit() { local s=$(date +%s%N) e; kill -TERM "$1"; wait "$1" 2>/dev/null; e=$?; echo "SIGTERM to $(for v in whole front back next room bare; do p=PID_$v; [ "${!p:-}" = "$1" ] && echo $v; done): exit $e after $(( ($(date +%s%N)-s)/1000000 )) ms"; }
probe() { echo "$2: healthz $(curl -sS -o "$R/h.json" -w '%{http_code}' -m 5 "$1/healthz") readyz $(curl -sS -w ' %{http_code}' -m 5 "$1/readyz" | tr -d '\n') $(jq -c 'with_entries(select(.key|test("^(ok|db|outbox)")))' "$R/h.json")"; }
inbox() { grep -iE 'machine|inbox|one (event )?at a time' "$R/$1.log" | grep -E 'level=(WARN|ERROR)' | sed -E 's/time=[^ ]+ //' | sort | uniq -c | cut -c1-420; }
api() { curl -sS -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' "$@"; }
unsent() { q 'select count(*) from events where published_at is null'; }
outboxconn() { echo "$1: lines of the outbox's connection $(grep -c 'dispatch-outbox' "$R/$1.log"), takes of the hold $(took $1), roles $(grep -oE 'msg="dispatch: roles" roles=[^ ]+' "$R/$1.log" | head -1 | cut -d= -f3)"; }
log "1. one process with all roles"; start whole DISPATCH_ROLES=all ENVOY_MACHINE_ID=tester-whole || { tail -5 "$R/whole.log" | cut -c1-400; exit 1; }
for _ in $(seq 1 100); do [ "$(took whole)" -ge 1 ] && break; sleep 0.2; done
curl -sS -o /dev/null "$URL_whole/auth/_dev/signin?login=ada@example.com"
api -X POST "$URL_whole/api/v1/projects" -d '{"key":"TROLE","name":"tester roles","default_assignee":"ada@example.com","actor":{"kind":"session","id":"tester"}}' -o /dev/null -w 'project %{http_code}\n'
ISSUE=$(api -X POST "$URL_whole/api/v1/issues" -d '{"project":"TROLE","title":"roles","actor":{"kind":"session","id":"tester"}}' | jq -r .key)
api -X POST "$URL_whole/api/v1/issues/$ISSUE/messages" -d '{"body":"template","actor":{"kind":"session","id":"tester"}}' -o /dev/null -w "$ISSUE message %{http_code}\n"
ISSUE2=$(api -X POST "$URL_whole/api/v1/issues" -d '{"project":"TROLE","title":"written through the api process","actor":{"kind":"session","id":"tester"}}' | jq -r .key)
drained; TEMPLATE=$(q "select max(id) from events where issue_key='$ISSUE' and type like '%message%'")
COLS=$(q "select string_agg(quote_ident(attname), ',' order by attnum) from pg_attribute where attrelid='events'::regclass and attnum>0 and not attisdropped and attgenerated='' and attidentity='' and attname in ('seq','issue_key','artifact_id','project_key','type','actor','payload','notify')")
PICK=$(sed -E "s/(^|,)seq(,|$)/\1(select max(seq) from events where issue_key='$ISSUE')+g\2/" <<<"$COLS")
sleep 1; commit 30 "whole"; drained; echo "whole: $(metrics "$URL_whole")"; probe "$URL_whole" whole; outboxconn whole; stream; stoppit "$PID_whole"
log "2. an api process alone, with the variable"; start front DISPATCH_ROLES=api ENVOY_MACHINE_ID=tester-front || { tail -5 "$R/front.log" | cut -c1-400; exit 1; }
probe "$URL_front" front; commit 30 "no worker runs"; sleep 6; echo "unsent after 6 s: $(unsent)"; outboxconn front; probe "$URL_front" "front, 30 events waiting"
log "3. a worker beside it"; start back DISPATCH_ROLES=worker ENVOY_MACHINE_ID=tester-back || { tail -5 "$R/back.log" | cut -c1-400; exit 1; }
settled back; echo "back, the 30 it found: $(metrics "$URL_back")"; stream; probe "$URL_back" back; commit 30 "in back's turn"; drained; echo "back: $(metrics "$URL_back")"; outboxconn back; stream
seq 1 40 | xargs -P 8 -I{} curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' -X POST "$URL_front/api/v1/issues/$ISSUE2/messages" -d '{"body":"through the api process {}","actor":{"kind":"session","id":"tester"}}' | sort | uniq -c
drained; echo "after 40 messages written through front: $(metrics "$URL_back")"; ISSUE=$ISSUE2 stream
log "4. the worker killed"; kill -KILL "$PID_back"; sleep 1; probe "$URL_front" "front, no worker"; commit 30 "no worker runs"; sleep 3; echo "unsent: $(unsent)"
start next DISPATCH_ROLES=worker ENVOY_MACHINE_ID=tester-next && { settled next; echo "next: $(metrics "$URL_next")"; stream; }
log "5. natsd restarts under both"; b=$(grep -c 'dev-stack: natsd restarted' "$OUT"); : >"$R/s.txt"; ( for _ in $(seq 1 150); do echo "front $(curl -sS -o /dev/null -m 2 -w '%{http_code}' "$URL_front/healthz") $(curl -sS -o /dev/null -m 2 -w '%{http_code}' "$URL_front/readyz") next $(curl -sS -o /dev/null -m 2 -w '%{http_code}' "$URL_next/healthz")" >>"$R/s.txt"; sleep 0.1; done ) & S=$!
kill -USR1 "$DEV_STACK_PID"; sleep 1; commit 30 "natsd restarting"; for _ in $(seq 1 120); do [ "$(grep -c 'dev-stack: natsd restarted' "$OUT")" -gt "$b" ] && break; sleep 0.5; done; wait $S; sort "$R/s.txt" | uniq -c; drained; stream
log "6. a rooms process, with the variable"; start room DISPATCH_ROLES=rooms ENVOY_MACHINE_ID=tester-room && { probe "$URL_room" room; outboxconn room; stoppit "$PID_room"; }
log "7. a worker without the variable"; stoppit "$PID_next"; start bare DISPATCH_ROLES=worker && { settled bare; commit 30 "bare"; drained; echo "bare: $(metrics "$URL_bare")"; probe "$URL_bare" bare; stream; }
echo "attempts counted: $(q "select coalesce(sum(attempt_count),0) from events where issue_key='$ISSUE'")"
for p in front next bare; do echo "$p errors:"; grep -E 'level=ERROR' "$R/$p.log" | sed -E 's/time=[^ ]+ //; s/instance=[^ ]+ //' | sort | uniq -c | sort -rn | head -4 | cut -c1-220; done
for p in "$PID_front" "$PID_bare"; do stoppit "$p"; done; psql "$DBURL" -Atqc "drop database $NAME" && echo "dropped $NAME"
log done
