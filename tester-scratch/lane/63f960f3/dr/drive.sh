#!/usr/bin/env bash
# drive-parta.sh <dispatch binary> <steps|wake> <name>: part A of #12926 on real programs. steps: main's listener (generation 9) makes ENVOY_NOTIFICATIONS and allow_batched is set on; part A's listener takes over, main's comes back, part A's again, each beside the running Dispatch, with 20 messages after each. wake: a controller feed whose retry is an hour away is sent once a session claims the controller's role.
set -uo pipefail
R=/work/tmp/drive; DIS=$1 WHAT=$2 NAME=$3; TOOL=$R/zzstreamtool; S=$R/run-$NAME; rm -rf $S; mkdir -p $S/bin
log() { echo "== $(date -u +%T) $*"; }
cp $R/bin-a/* $S/bin/; cp "$DIS" $S/bin/dispatch; [ $WHAT = steps ] && cp $R/bin-main/listener $S/bin/listener
OUT=$S/devstack.out; : >"$OUT"; export LEGION_TEST_PG_DSN="${DISPATCH_TEST_DATABASE_URL:?}"
setsid $RT_ROOT/packages/envoy/scripts/dev-stack.sh --binaries $S/bin >"$OUT" 2>&1 & STACK=$!
trap 'kill -TERM "${DEV_STACK_PID:-$STACK}" 2>/dev/null; wait $STACK 2>/dev/null' EXIT
for _ in $(seq 1 240); do grep -q 'dev-stack: ready\.' "$OUT" && break; kill -0 $STACK 2>/dev/null || break; sleep 1; done
grep -q 'dev-stack: ready\.' "$OUT" || { log "dev-stack did not get ready"; tail -25 "$OUT" | cut -c1-300; exit 1; }
eval "$(grep -E '^\s*export (DISPATCH_URL|DISPATCH_TOKEN|NATS_URLS|DEV_STACK_DIR|DEV_STACK_PID|ENVOY_URL|ENVOY_TOKEN)=' "$OUT" | sed 's/^\s*//')"
BIN_DIR=$(grep -oE 'binaries: +[^ ]+' "$OUT" | awk '{print $2}'); DP=$(pgrep -f -- "$BIN_DIR/dispatch\$" | head -1); DB=$(tr '\0' '\n' <"/proc/$DP/environ" | sed -n 's/^DATABASE_URL=//p')
q() { psql "$DB" -Atq -v ON_ERROR_STOP=1 -c "$1"; }
api() { curl -sS -m 10 -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' "$@"; }
envoy() { curl -sS -m 10 -H "Authorization: Bearer $ENVOY_TOKEN" -H 'Content-Type: application/json' "$@"; }
probes() { echo "listener readyz $(curl -sS -m 5 -o /dev/null -w '%{http_code}' "$ENVOY_URL/readyz"), dispatch healthz $(curl -sS -m 5 -o /dev/null -w '%{http_code}' "$DISPATCH_URL/healthz") readyz $(curl -sS -m 5 -o /dev/null -w '%{http_code}' "$DISPATCH_URL/readyz")"; }
curl -sS -o /dev/null "$DISPATCH_URL/auth/_dev/signin?login=ada@example.com"
api -X POST "$DISPATCH_URL/api/v1/projects" -d '{"key":"TPARTA","name":"tester part A","default_assignee":"ada@example.com","actor":{"kind":"session","id":"tester"}}' -o /dev/null -w 'project %{http_code}\n'
ISSUE=$(api -X POST "$DISPATCH_URL/api/v1/issues" -d '{"project":"TPARTA","title":"part A","actor":{"kind":"session","id":"tester"}}' | jq -r .key); echo "issue $ISSUE"
SENT=0
traffic() { # 20 messages, then every event published and the lane stored once in order
  seq 1 20 | xargs -P 8 -I{} curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $DISPATCH_TOKEN" -H 'Content-Type: application/json' -X POST "$DISPATCH_URL/api/v1/issues/$ISSUE/messages" -d "{\"body\":\"$1 {}\",\"actor\":{\"kind\":\"session\",\"id\":\"tester\"}}" | sort | uniq -c | tr '\n' ' '; SENT=$((SENT+20))
  local left; for _ in $(seq 1 150); do left=$(q 'select count(*) from events where published_at is null'); [ "$left" = 0 ] && break; sleep 0.2; done
  "$TOOL" dump "notifications.dispatch.issue.$ISSUE.message.created" >"$S/dump.txt"
  echo "$1: unpublished $left; stream holds $(wc -l <"$S/dump.txt") of $SENT, twice $(awk '{print $3}' "$S/dump.txt" | sort | uniq -d | wc -l), in order $(awk '{print $3}' "$S/dump.txt" | sort -n -c 2>/dev/null && echo yes || echo NO)"; }
swap() { cp "$1" "$BIN_DIR/listener.new" && mv -f "$BIN_DIR/listener.new" "$BIN_DIR/listener"; local b; b=$(grep -c 'dev-stack: listener restarted' "$OUT"); kill -USR2 "$DEV_STACK_PID"; for _ in $(seq 1 120); do [ "$(grep -c 'dev-stack: listener restarted' "$OUT")" -gt "$b" ] && break; sleep 1; done; for _ in $(seq 1 60); do [ "$(curl -sS -m 5 -o /dev/null -w '%{http_code}' "$ENVOY_URL/readyz")" = 200 ] && break; sleep 0.5; done; sleep 2; }
warns() { grep -hE 'level=(WARN|ERROR)|"level":"(warn|error)"' "$DEV_STACK_DIR"/logs/listener.log 2>/dev/null | sed -E 's/time=[^ ]+ //; s/"time":"[^"]*",?//' | cut -c1-220 | sort | uniq -c | sort -rn | head -5; }
log "$NAME: dispatch $(sha256sum "$DIS" | cut -c1-12)"; "$TOOL" show; probes
if [ $WHAT = steps ]; then
  log "1. main's listener, generation 9; allow_batched set on"; "$TOOL" set-batched true; "$TOOL" show; traffic first
  log "2. part A's listener takes over"; swap $R/bin-a/listener; "$TOOL" show; probes; traffic second; warns
  log "3. main's listener comes back"; swap $R/bin-main/listener; "$TOOL" show; probes; traffic third; warns
  log "4. part A's listener again"; swap $R/bin-a/listener; "$TOOL" show; probes; traffic fourth; warns
  log "5. part A's listener with ENVOY_STREAMS_OPERATOR_MADE=1"; printf '#!/bin/bash\nexec env ENVOY_STREAMS_OPERATOR_MADE=1 %s "$@"\n' $R/bin-a/listener > $S/wrapped; chmod +x $S/wrapped; swap $S/wrapped; "$TOOL" show; probes; traffic fifth; warns
  echo "the running listener's setting: $(for p in $(pgrep -f "$R/bin-a/listener"); do tr '\0' '\n' </proc/$p/environ | grep ENVOY_STREAMS; done | sort -u)"
  log "6. main's listener again, after it"; swap $R/bin-main/listener; "$TOOL" show; probes; traffic sixth; warns
fi
cp "$OUT" "$DEV_STACK_DIR"/logs/*.log /work/tester-proof/ 2>/dev/null; log done
