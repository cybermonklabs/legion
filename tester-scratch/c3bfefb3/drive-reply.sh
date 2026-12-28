#!/usr/bin/env bash
# Real binaries of the head: the outbox's reply path as an operator meets it.
# 1. dev-stack: probes and a burst stored once, in order.
# 2. natsd restarted under Dispatch (USR1): /healthz and /readyz sampled every 100 ms through the
#    restart, then a backlog committed during a second restart, stored once, in order.
# 3. a second Dispatch process started with NATS down: probes and API, then NATS let in through a
#    forwarder: probes, then its outbox takes the publisher hold (the first one stopped) and sends.
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester-v41-hAjXgJ
R=$T/real
F=$T/clone
H=$(git -C "$F" rev-parse HEAD)
TOOL=$R/zzstreamtool
log() { echo "== $(date -u +%T) $*"; }
mkdir -p "$R/bin" "$T/bin"
if [ ! -x "$R/bin/dispatch" ] || [ "$(cat "$R/bin/.head" 2>/dev/null)" != "$H" ]; then
  log "build at $H"
  (cd "$F/packages/envoy" && GOWORK=off go build -o "$R/bin/" ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dispatch \
    ./cmd/listener ./cmd/cipher ./cmd/cipher-helper ./internal/testnats/cmd/natsd ./cmd/natsprobe ./internal/testnats/cmd/fixturebuckets) || exit 1
  mv "$R/bin/cipherd" "$R/bin/broker"; mv "$R/bin/cipher" "$R/bin/agent-secrets"; mv "$R/bin/cipher-helper" "$R/bin/agent-secrets-helper"
  echo "$H" >"$R/bin/.head"
fi
if [ ! -x "$TOOL" ]; then
  mkdir -p "$F/packages/envoy/internal/zzst" && cp "$T/prior/tester-scratch/r3/scripts/zzstreamtool-main.go" "$F/packages/envoy/internal/zzst/main.go"
  (cd "$F/packages/envoy" && GOWORK=off go build -o "$TOOL" ./internal/zzst); rm -rf "$F/packages/envoy/internal/zzst"
fi
[ -z "$(git -C "$F" status --short)" ] || { log "checkout not clean"; git -C "$F" status --short; exit 1; }
OUT=$R/devstack.out
: >"$OUT"
setsid "$F/packages/envoy/scripts/dev-stack.sh" --binaries "$R/bin" >"$OUT" 2>&1 &
STACK=$!
cleanup() { [ -n "${D2:-}" ] && kill -TERM "$D2" 2>/dev/null; [ -n "${FWD:-}" ] && kill "$FWD" 2>/dev/null; [ -n "${DISPATCH_PID:-}" ] && kill -CONT "$DISPATCH_PID" 2>/dev/null; kill -TERM "$DEV_STACK_PID" 2>/dev/null; wait "$STACK" 2>/dev/null; }
trap cleanup EXIT
for _ in $(seq 1 240); do grep -q 'dev-stack: ready\.' "$OUT" && break; kill -0 $STACK 2>/dev/null || break; sleep 1; done
grep -q 'dev-stack: ready\.' "$OUT" || { log "dev-stack did not get ready"; tail -40 "$OUT"; exit 1; }
eval "$(grep -E '^\s*export (DISPATCH_URL|DISPATCH_TOKEN|NATS_URLS|DEV_STACK_DIR|DEV_STACK_PID|ENVOY_URL)=' "$OUT" | sed 's/^\s*//')"
LOGS=$DEV_STACK_DIR/logs
api() { curl -sS -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' "$@"; }
probes() { # url label
  local h r l
  h=$(curl -sS -o "$R/h.json" -w '%{http_code}' -m 5 "$1/healthz"); r=$(curl -sS -w ' %{http_code}' -m 5 "$1/readyz" | tr -d '\n'); l=$(curl -sS -o /dev/null -w '%{http_code}' -m 5 "$1/livez")
  echo "$2: healthz $h readyz $r livez $l $(jq -c '{ok,db,nats,outbox_nats,outbox_inbox,outbox_inbox_refused,outbox_one_at_a_time}' "$R/h.json" 2>/dev/null)"
}
burst() { # url issue count label
  seq 1 "$3" | xargs -P 16 -I{} curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' \
    -X POST "$1/api/v1/issues/$2/messages" -d "{\"body\":\"$4 {}\",\"actor\":{\"kind\":\"session\",\"id\":\"tester-burst\"}}" | sort | uniq -c | tr '\n' ' '; echo
}
order() { # subject filter
  "$TOOL" dump "$1" >"$R/dump.txt"
  echo "$(wc -l <"$R/dump.txt") messages, $(awk '{print $3}' "$R/dump.txt" | sort | uniq -d | wc -l) event ids twice, ascending: $(awk '{print $3}' "$R/dump.txt" | sort -n -c 2>/dev/null && echo yes || echo NO)"
}
unpublished() { psql "$DISPATCH_DB" -Atc "select count(*) from events where published_at is null" 2>&1; }
BIN_DIR=$(grep -oE 'binaries: +[^ ]+' "$OUT" | awk '{print $2}')
DISPATCH_PID=$(pgrep -f -- "$BIN_DIR/dispatch\$" | head -1)
[ -n "$DISPATCH_PID" ] || { log "no Dispatch process under $BIN_DIR"; exit 1; }
DISPATCH_DB=$(tr '\0' '\n' <"/proc/$DISPATCH_PID/environ" | sed -n 's/^DATABASE_URL=//p')
log "1. dev-stack at $H; Dispatch pid $DISPATCH_PID"
probes "$DISPATCH_URL" "dispatch 1 at start"
curl -sS -o /dev/null -w 'signin %{http_code}\n' "$DISPATCH_URL/auth/_dev/signin?login=ada@example.com"
api -X POST "$DISPATCH_URL/api/v1/projects" -d '{"key":"TREPLY","name":"tester reply path","default_assignee":"ada@example.com","actor":{"kind":"session","id":"tester-burst"}}' | head -c 200; echo
ISSUE=$(api -X POST "$DISPATCH_URL/api/v1/issues" -d '{"project":"TREPLY","title":"reply path","actor":{"kind":"session","id":"tester-burst"}}' | tee "$R/issue.json" | jq -r '.key')
echo "issue=$ISSUE"
burst "$DISPATCH_URL" "$ISSUE" 40 "first"; sleep 5
echo "after the first burst: $(order "notifications.dispatch.issue.$ISSUE.>"); unpublished events: $(unpublished)"

log "2. natsd restarted under Dispatch: the probes sampled every 100 ms"
before=$(grep -c 'dev-stack: natsd restarted' "$OUT")
( for _ in $(seq 1 250); do
    h=$(curl -sS -o "$R/s.json" -w '%{http_code}' -m 2 "$DISPATCH_URL/healthz"); r=$(curl -sS -o /dev/null -w '%{http_code}' -m 2 "$DISPATCH_URL/readyz")
    echo "$h $r $(jq -c '[.outbox_nats,.outbox_inbox,.nats]' "$R/s.json" 2>/dev/null)"; sleep 0.1
  done ) >"$R/samples.txt" &
SAMPLER=$!
sleep 1; kill -USR1 "$DEV_STACK_PID"
for _ in $(seq 1 120); do [ "$(grep -c 'dev-stack: natsd restarted' "$OUT")" -gt "$before" ] && break; sleep 1; done
wait $SAMPLER
echo "samples (count status-healthz status-readyz [outbox_nats,outbox_inbox,nats]):"; uniq -c "$R/samples.txt"
probes "$DISPATCH_URL" "dispatch 1 after the restart"
log "2b. a backlog committed during a second natsd restart"
before=$(grep -c 'dev-stack: natsd restarted' "$OUT")
kill -USR1 "$DEV_STACK_PID"; burst "$DISPATCH_URL" "$ISSUE" 40 "backlog"
for _ in $(seq 1 120); do [ "$(grep -c 'dev-stack: natsd restarted' "$OUT")" -gt "$before" ] && break; sleep 1; done
sleep 12
probes "$DISPATCH_URL" "dispatch 1 after the backlog"
echo "after the backlog: $(order "notifications.dispatch.issue.$ISSUE.>"); unpublished events: $(unpublished)"

log "3. a second Dispatch, on a database of its own, started with NATS down"
NATS_HOSTPORT=${NATS_URLS#nats://}; NATS_HOSTPORT=${NATS_HOSTPORT%%,*}
FPORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
DPORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
DB2NAME=tester_down_$$
DB2=$(python3 -c 'import sys,urllib.parse as u;p=u.urlsplit(sys.argv[1]);print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$DISPATCH_DB" "$DB2NAME")
psql "$DISPATCH_DB" -Atc "create database $DB2NAME" || exit 1
mapfile -t ENV2 < <(tr '\0' '\n' <"/proc/$DISPATCH_PID/environ" | grep -vE '^(DISPATCH_LISTEN_FD|NATS_URLS|ENVOY_MACHINE_ID|DISPATCH_PORT|DATABASE_URL|DISPATCH_SERVER_URL)=')
env -i "${ENV2[@]}" DISPATCH_SERVER_URL="http://127.0.0.1:$DPORT" DATABASE_URL="$DB2" NATS_URLS="nats://127.0.0.1:$FPORT" ENVOY_MACHINE_ID=tester-second DISPATCH_PORT="$DPORT" "$R/bin/dispatch" >"$R/dispatch2.log" 2>&1 &
D2=$!
D2URL="http://127.0.0.1:$DPORT"
started=$(date +%s.%N)
for _ in $(seq 1 1200); do curl -sS -o /dev/null -m 1 "$D2URL/livez" 2>/dev/null && break; kill -0 $D2 2>/dev/null || break; sleep 0.1; done
echo "dispatch 2 answered /livez after $(python3 -c "print(round($(date +%s.%N)-$started,1))") s; alive: $(kill -0 $D2 2>/dev/null && echo yes || echo no); $(grep -o 'listening.*since_start_ms=[0-9]*' "$R/dispatch2.log")"
for i in 1 2 3; do probes "$D2URL" "dispatch 2, NATS down, read $i"; sleep 2; done
curl -sS -o /dev/null -w 'dispatch 2 signin %{http_code}\n' "$D2URL/auth/_dev/signin?login=ada@example.com"
api -X POST "$D2URL/api/v1/projects" -d '{"key":"TDOWN","name":"tester started down","default_assignee":"ada@example.com","actor":{"kind":"session","id":"tester-burst"}}' -o /dev/null -w 'dispatch 2 POST project with NATS down %{http_code}\n'
ISSUE2=$(api -X POST "$D2URL/api/v1/issues" -d '{"project":"TDOWN","title":"started down","actor":{"kind":"session","id":"tester-burst"}}' | jq -r '.key')
echo "dispatch 2 issue $ISSUE2; 20 messages with NATS down: $(burst "$D2URL" "$ISSUE2" 20 "down")"
echo "dispatch 2's unpublished events with NATS down: $(psql "$DB2" -Atc 'select count(*) from events where published_at is null')"
probes "$D2URL" "dispatch 2 after its commits, NATS down"
log "3b. NATS let in at dispatch 2's address through a forwarder; the probes sampled every 100 ms"
( for _ in $(seq 1 200); do
    h=$(curl -sS -o "$R/s2.json" -w '%{http_code}' -m 2 "$D2URL/healthz"); r=$(curl -sS -o /dev/null -w '%{http_code}' -m 2 "$D2URL/readyz")
    echo "$h $r $(jq -c '[.outbox_nats,.outbox_inbox,.nats]' "$R/s2.json" 2>/dev/null)"; sleep 0.1
  done ) >"$R/samples2.txt" &
SAMPLER=$!
sleep 1
python3 - "$FPORT" "$NATS_HOSTPORT" <<'PY' >"$R/fwd.log" 2>&1 &
import socket, sys, threading
lport = int(sys.argv[1]); host, port = sys.argv[2].rsplit(":", 1)
srv = socket.socket(); srv.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); srv.bind(("127.0.0.1", lport)); srv.listen(64)
def pipe(a, b):
    try:
        while True:
            d = a.recv(65536)
            if not d: break
            b.sendall(d)
    except OSError: pass
    finally:
        for s in (a, b):
            try: s.shutdown(socket.SHUT_RDWR)
            except OSError: pass
while True:
    c, _ = srv.accept(); u = socket.create_connection((host, int(port)))
    threading.Thread(target=pipe, args=(c, u), daemon=True).start(); threading.Thread(target=pipe, args=(u, c), daemon=True).start()
PY
FWD=$!
wait $SAMPLER
echo "samples (count healthz readyz [outbox_nats,outbox_inbox,nats]):"; uniq -c "$R/samples2.txt"
for i in $(seq 1 12); do u=$(psql "$DB2" -Atc 'select count(*) from events where published_at is null'); echo "+$((i*5-5))s dispatch 2's unpublished events: $u"; [ "$u" = 0 ] && break; sleep 5; done
probes "$D2URL" "dispatch 2 once NATS is up"
echo "dispatch 2's issue on the stream: $(order "notifications.dispatch.issue.$ISSUE2.>")"
grep -E 'reply path|outbox' "$R/dispatch2.log" | cut -c1-240 | head -12
kill -TERM "$D2"; wait "$D2" 2>/dev/null; D2=
psql "$DISPATCH_DB" -Atc "drop database $DB2NAME" >/dev/null && echo "dropped $DB2NAME"
log "4. a machine id that holds a double quote: config check, then a start with NATS up"
DB3NAME=tester_quoted_$$
DB3=$(python3 -c 'import sys,urllib.parse as u;p=u.urlsplit(sys.argv[1]);print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$DISPATCH_DB" "$DB3NAME")
psql "$DISPATCH_DB" -Atc "create database $DB3NAME" >/dev/null || exit 1
QPORT=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
env -i "${ENV2[@]}" DISPATCH_SERVER_URL="http://127.0.0.1:$QPORT" DATABASE_URL="$DB3" NATS_URLS="$NATS_URLS" ENVOY_MACHINE_ID='host"1' DISPATCH_PORT="$QPORT" "$R/bin/dispatch" config check >"$R/quoted-check.out" 2>&1
echo "config check with ENVOY_MACHINE_ID=host\"1: exit $? $(tr '\n' ' ' <"$R/quoted-check.out" | cut -c1-300)"
env -i "${ENV2[@]}" DISPATCH_SERVER_URL="http://127.0.0.1:$QPORT" DATABASE_URL="$DB3" NATS_URLS="$NATS_URLS" ENVOY_MACHINE_ID='host"1' DISPATCH_PORT="$QPORT" "$R/bin/dispatch" >"$R/quoted.log" 2>&1 &
Q=$!
for _ in $(seq 1 600); do kill -0 $Q 2>/dev/null || break; curl -sS -o /dev/null -m 1 "http://127.0.0.1:$QPORT/livez" 2>/dev/null && break; sleep 0.1; done
if kill -0 $Q 2>/dev/null; then probes "http://127.0.0.1:$QPORT" "quoted machine id, serving"; kill -TERM $Q; wait $Q 2>/dev/null; else wait $Q; echo "quoted machine id: the process exited with status $?"; fi
grep -E 'level=ERROR' "$R/quoted.log" | head -3 | cut -c1-300
psql "$DISPATCH_DB" -Atc "drop database $DB3NAME" >/dev/null && echo "dropped $DB3NAME"
log "done"
