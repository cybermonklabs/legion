#!/usr/bin/env bash
# Real binaries: main's listener (the merge base's generation) makes ENVOY_NOTIFICATIONS, the stream is set to allow
# batches as INFRA-7052's row sets it, the head's listener restarts over it; then a burst through the head's Dispatch.
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester
R=$T/real3
REPO=/legion/repos/github.com/cybermonklabs/legion
HEAD_COMMIT=ef808e8fe6e2467005d4c43de286b5ce073a5fe6
MAIN_COMMIT=83ec432bfbab45271b3ecc5d9cdc974c1f869f22
TOOL=$T/bin/zzstreamtool
log() { echo "== $*"; }
if [ ! -x "$R/bin-start/listener" ]; then
  rm -rf "$R/src-main" && mkdir -p "$R/src-main" && git -C "$REPO" archive "$MAIN_COMMIT" packages/envoy | tar -x -C "$R/src-main"
  mkdir -p "$R/bin-head" "$R/bin-start"
  (cd "$T/fullclone/packages/envoy" && GOWORK=off go build -o "$R/bin-head/" ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dispatch \
    ./cmd/listener ./cmd/cipher ./cmd/cipher-helper ./internal/testnats/cmd/natsd ./cmd/natsprobe ./internal/testnats/cmd/fixturebuckets) || exit 1
  mv "$R/bin-head/cipherd" "$R/bin-head/broker"; mv "$R/bin-head/cipher" "$R/bin-head/agent-secrets"; mv "$R/bin-head/cipher-helper" "$R/bin-head/agent-secrets-helper"
  (cd "$R/src-main/packages/envoy" && GOWORK=off go build -o "$R/listener-main" ./cmd/listener) || exit 1
  cp "$R/bin-head/"* "$R/bin-start/" && cp "$R/listener-main" "$R/bin-start/listener"
fi
log "generations: main $(grep -h 'streamConfigGeneration = ' "$R/src-main/packages/envoy/internal/bus/stream.go") head $(grep -h 'streamConfigGeneration = ' "$T/fullclone/packages/envoy/internal/bus/stream.go")"
OUT=$R/devstack.out
: >"$OUT"
setsid "$T/fullclone/packages/envoy/scripts/dev-stack.sh" --binaries "$R/bin-start" >"$OUT" 2>&1 &
STACK=$!
for _ in $(seq 1 240); do grep -q 'dev-stack: ready\.' "$OUT" && break; kill -0 $STACK 2>/dev/null || break; sleep 1; done
grep -q 'dev-stack: ready\.' "$OUT" || { log "dev-stack did not get ready"; tail -40 "$OUT"; kill -TERM $STACK 2>/dev/null; exit 1; }
eval "$(grep -E '^\s*export (DISPATCH_URL|DISPATCH_TOKEN|NATS_URLS|DEV_STACK_DIR|DEV_STACK_PID|ENVOY_URL)=' "$OUT" | sed 's/^\s*//')"
BIN_DIR=$(grep -oE 'binaries: +[^ ]+' "$OUT" | awk '{print $2}')
LOGS=$DEV_STACK_DIR/logs
api() { curl -sS -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' "$@"; }
burst() { # issue count label
  seq 1 "$2" | xargs -P 16 -I{} curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' \
    -X POST "$DISPATCH_URL/api/v1/issues/$1/messages" -d "{\"body\":\"$3 {}\",\"actor\":{\"kind\":\"session\",\"id\":\"tester-burst\"}}" | sort | uniq -c | tr '\n' ' '; echo
}
order() { # subject filter
  "$TOOL" dump "$1" >"$R/dump.txt"
  echo "$(wc -l <"$R/dump.txt") messages, $(awk '{print $3}' "$R/dump.txt" | sort | uniq -d | wc -l) event ids twice, ascending: $(awk '{print $3}' "$R/dump.txt" | sort -n -c 2>/dev/null && echo yes || echo NO), msgid forms: $(awk '{print substr($4,1,12)}' "$R/dump.txt" | sort | uniq -c | tr '\n' ' ')"
}
metrics() { curl -sS "$DISPATCH_URL/metrics" | grep -E '^envoy_dispatch_outbox_(windows_total|send_seconds_count)'; }
log "1. the stream as main's listener wrote it"; "$TOOL" show
log "2. allow_batched set on, as INFRA-7052's row sets it"; "$TOOL" set-batched true; "$TOOL" show
log "3. the head's listener replaces main's: binary swapped, listener restarted"
cp "$R/bin-head/listener" "$BIN_DIR/listener"
kill -USR2 "$DEV_STACK_PID"
for _ in $(seq 1 120); do grep -q 'dev-stack: listener restarted' "$OUT" && break; sleep 1; done
grep 'dev-stack: listener restarted\|restarting the listener' "$OUT"
sleep 5; "$TOOL" show
lh() { curl -sS -o "$R/lh.json" -w "listener healthz %{http_code} " "$ENVOY_URL/healthz"; head -c 200 "$R/lh.json"; echo; }
log "3a. the head's listener health after its restart (role lane core subscription)"; lh
log "3b. Dispatch readiness and health with its outbox connection"
curl -sS -o /dev/null -w "readyz %{http_code}\n" "$DISPATCH_URL/readyz"; curl -sS -o /dev/null -w "healthz %{http_code}\n" "$DISPATCH_URL/healthz"; curl -sS -o /dev/null -w "livez %{http_code}\n" "$DISPATCH_URL/livez"; curl -sS "$DISPATCH_URL/healthz" | jq -c "{ok, nats, outbox_nats, outbox_inbox_refused, outbox_publisher}"
grep -o "ENVOY_MACHINE_ID=[^ ]*" "$OUT" | head -2
log "4. a project, an issue, a burst of 80 messages"
curl -sS -o /dev/null -w 'signin %{http_code}\n' "$DISPATCH_URL/auth/_dev/signin?login=ada@example.com"
api -X POST "$DISPATCH_URL/api/v1/projects" -d '{"key":"TBURST","name":"tester burst","default_assignee":"ada@example.com","actor":{"kind":"session","id":"tester-burst"}}' | head -c 300; echo
ISSUE=$(api -X POST "$DISPATCH_URL/api/v1/issues" -d '{"project":"TBURST","title":"burst","actor":{"kind":"session","id":"tester-burst"}}' | tee "$R/issue.json" | jq -r '.key')
[ "$ISSUE" = null ] && head -c 300 "$R/issue.json"
echo "issue=$ISSUE"
burst "$ISSUE" 80 "burst"; sleep 6
metrics
echo "legacy subject: $(order "notifications.dispatch.issue.$ISSUE.>")"
echo "project subject: $(order "notifications.dispatch.issue.TBURST.$ISSUE.>")"
outage() { # issue count label: a backlog commits while natsd restarts, so the outbox sends it in lanes of many events
  local before; before=$(grep -c 'dev-stack: natsd restarted' "$OUT")
  kill -USR1 "$DEV_STACK_PID"; burst "$1" "$2" "$3"
  for _ in $(seq 1 120); do [ "$(grep -c 'dev-stack: natsd restarted' "$OUT")" -gt "$before" ] && break; sleep 1; done
  sleep 12
}
log "4b. a backlog committed during a natsd restart, sent once NATS is back"
outage "$ISSUE" 60 "backlog"; metrics
echo "legacy subject: $(order "notifications.dispatch.issue.$ISSUE.>")"
log "5. the stream refuses batches, then takes them again (each with a backlog)"
"$TOOL" set-batched false; outage "$ISSUE" 40 "refused"; metrics
"$TOOL" set-batched true; outage "$ISSUE" 40 "taken"; metrics
grep -h 'fast batch' "$LOGS/dispatch.log" | cut -c1-200
echo "legacy subject after: $(order "notifications.dispatch.issue.$ISSUE.>")"
log "6. a keeper pass or restart of the head's listener keeps the setting"
kill -USR2 "$DEV_STACK_PID"; for _ in $(seq 1 120); do [ "$(grep -c 'dev-stack: listener restarted' "$OUT")" -ge 2 ] && break; sleep 1; done; sleep 5; "$TOOL" show; lh
log "7. listener health across a natsd restart"; kill -USR1 "$DEV_STACK_PID"; for _ in $(seq 1 120); do [ "$(grep -c 'dev-stack: natsd restarted' "$OUT")" -ge 4 ] && break; sleep 1; done; for i in 1 2 3 4 5 6; do sleep 2; lh; done
kill -TERM "$DEV_STACK_PID" 2>/dev/null; wait $STACK 2>/dev/null
log "done"
