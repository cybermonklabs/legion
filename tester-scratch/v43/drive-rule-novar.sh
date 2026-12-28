#!/usr/bin/env bash
# drive-rule.sh: the head's real programs and the rule for an event that may have been sent before.
# A. The holder is killed (SIGKILL) after the stream stored a batch and before its record; the next
#    process sends those events alone, once each, and a later commit goes as one batch.
# B. The holder is stopped (SIGSTOP) past its 6 s hold while a second process takes over, sends a new
#    commit and cannot record it; the first wakes (SIGCONT) and must send nothing.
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
start() { # name -> sets PID_<name>, URL_<name>
  local port; port=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
  set -m; env -i "${ENV2[@]}" DISPATCH_SERVER_URL="http://127.0.0.1:$port" DATABASE_URL="$DB" ENVOY_MACHINE_ID="$(case $1 in two) ;; *) echo "tester-$1";; esac)" DISPATCH_DEV_SIGNIN_SHARED_KEY=tester-rule-shared DISPATCH_PORT="$port" "$R/bin/dispatch" >"$R/$1.log" 2>&1 &
  PIDS+=($!); set +m; declare -g "PID_$1=$!" "URL_$1=http://127.0.0.1:$port"
  for _ in $(seq 1 1200); do curl -sS -o /dev/null -m 1 "http://127.0.0.1:$port/livez" 2>/dev/null && return; kill -0 "${PIDS[-1]}" 2>/dev/null || { log "$1 exited"; tail -5 "$R/$1.log"; exit 1; }; sleep 0.1; done
}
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
log "A. at $H"; "$TOOL" set-batched true; "$TOOL" show
start one; for _ in $(seq 1 100); do [ "$(took one)" -ge 1 ] && break; sleep 0.2; done
curl -sS -o /dev/null "$URL_one/auth/_dev/signin?login=ada@example.com"
api() { curl -sS -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' "$@"; }
api -X POST "$URL_one/api/v1/projects" -d '{"key":"TRULE","name":"tester rule","default_assignee":"ada@example.com","actor":{"kind":"session","id":"tester"}}' -o /dev/null -w 'project %{http_code}\n'
ISSUE=$(api -X POST "$URL_one/api/v1/issues" -d '{"project":"TRULE","title":"rule","actor":{"kind":"session","id":"tester"}}' | jq -r .key)
api -X POST "$URL_one/api/v1/issues/$ISSUE/messages" -d '{"body":"template","actor":{"kind":"session","id":"tester"}}' -o /dev/null -w "$ISSUE message %{http_code}\n"
for _ in $(seq 1 50); do [ "$(q 'select count(*) from events where published_at is null')" = 0 ] && break; sleep 0.2; done
TEMPLATE=$(q "select max(id) from events where issue_key='$ISSUE' and type like '%message%'")
COLS=$(q "select string_agg(quote_ident(attname), ',' order by attnum) from pg_attribute where attrelid='events'::regclass and attnum>0 and not attisdropped and attgenerated='' and attidentity='' and attname in ('seq','issue_key','artifact_id','project_key','type','actor','payload','notify')")
PICK=$(sed -E "s/(^|,)seq(,|$)/\1(select max(seq) from events where issue_key='$ISSUE')+g\2/" <<<"$COLS")
echo "template $TEMPLATE; columns $COLS"; stream; metrics "$URL_one"; base=$(wc -l <"$R/dump.txt")
block; commit 30 "sent, then not recorded"; wait_stream $((base+60)); sleep 1; echo "one, record held: $(metrics "$URL_one")"; stream
kill -KILL "$PID_one"; echo "one killed"; unblock drop; stream
start two; for _ in $(seq 1 150); do [ "$(q 'select count(*) from events where published_at is null')" = 0 ] && break; sleep 0.2; done
echo "two, after the 30 it found: $(metrics "$URL_two")"; stream
commit 30 "new, in two's turn"; for _ in $(seq 1 100); do [ "$(q 'select count(*) from events where published_at is null')" = 0 ] && break; sleep 0.2; done
echo "two, after a new commit: $(metrics "$URL_two")"; stream
log "B. a second process, and the holder stopped past its hold"
start three; sleep 3; echo "three took the hold $(took three) times while two holds it"; b2=$(metrics "$URL_two"); base=$(wc -l <"$R/dump.txt")
kill -STOP "$PID_two"; sleep 1; echo "two is $(ps -o stat= -p "$PID_two") after SIGSTOP"; for _ in $(seq 1 150); do [ "$(took three)" -ge 1 ] && break; sleep 0.2; done; echo "three took the hold $(took three) times once two is stopped"
block; commit 30 "while two is stopped"; wait_stream $((base+60)); echo "three, record held: $(metrics "$URL_three")"
echo "two is $(ps -o stat= -p "$PID_two") before SIGCONT"; kill -CONT "$PID_two"; sleep 12; echo "two before: $b2"; echo "two after : $(metrics "$URL_two")"; stream
grep -E "no longer this turn|hold lost|gave up|stopped publishing" "$R/two.log" | tail -4 | cut -c1-260
unblock; for _ in $(seq 1 150); do [ "$(q 'select count(*) from events where published_at is null')" = 0 ] && break; sleep 0.2; done
echo "three, once its record goes on: $(metrics "$URL_three")"; echo "two  : $(metrics "$URL_two")"; stream
echo "attempts counted: $(q "select coalesce(sum(attempt_count),0) from events where issue_key='$ISSUE'")"
for p in two three; do echo "$p errors:"; grep -E 'level=(ERROR|WARN)' "$R/$p.log" | sed -E 's/time=[^ ]+ //' | sort | uniq -c | sort -rn | head -5 | cut -c1-220; done
for p in "$PID_two" "$PID_three"; do kill -TERM "$p"; done; wait "$PID_two" "$PID_three" 2>/dev/null; psql "$DBURL" -Atqc "drop database $NAME" && echo "dropped $NAME"
log done
