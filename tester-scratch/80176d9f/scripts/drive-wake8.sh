#!/usr/bin/env bash
# drive-parta.sh <dispatch binary> <steps|wake> <name>: part A of #12926 on real programs. steps: main's listener (generation 9) makes ENVOY_NOTIFICATIONS and allow_batched is set on; part A's listener takes over, main's comes back, part A's again, each beside the running Dispatch, with 20 messages after each. wake: a controller feed whose retry is an hour away is sent once a session claims the controller's role.
set -uo pipefail
W=$(cat /legion/scratch/tmp/infra9586-tester-current); R=$W/pa; DIS=$1 WHAT=$2 NAME=$3; TOOL=$R/zzstreamtool; S=$R/run-$NAME; rm -rf $S; mkdir -p $S/bin
log() { echo "== $(date -u +%T) $*"; }
cp $R/bin-a/* $S/bin/; cp "$DIS" $S/bin/dispatch; [ $WHAT = steps ] && cp $R/bin-main/listener $S/bin/listener
OUT=$S/devstack.out; : >"$OUT"; export DATABASE_URL="${LEGION_TEST_PG_DSN}"
setsid $R/a/packages/envoy/scripts/dev-stack.sh --binaries $S/bin >"$OUT" 2>&1 & STACK=$!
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
fi
log "wake: 8 feeds of 8 projects, each an hour from its retry, one claim at a time"
for k in 1 2 3 4 5 6 7 8; do api -X POST "$DISPATCH_URL/api/v1/projects" -d "{\"key\":\"TWK$k\",\"name\":\"tester wake $k\",\"default_assignee\":\"ada@example.com\",\"actor\":{\"kind\":\"session\",\"id\":\"tester\"}}" -o /dev/null
  ID[$k]=$(q "insert into events (project_key, seq, type, actor, payload, notify) select 'TWK$k', coalesce(max(seq),0)+1, 'controller.feed', '{\"kind\":\"system\",\"id\":\"controller-feed\"}', '{\"project\":\"TWK$k\",\"text\":\"a feed waiting for its controller\"}', false from events where project_key='TWK$k' returning id"); done
q "select pg_notify('dispatch_events','')" >/dev/null
for _ in $(seq 1 150); do [ "$(q "select count(*) from events where type='controller.feed' and published_at is null and next_attempt_at is not null")" = 8 ] && break; sleep 0.2; done
q "update events set next_attempt_at = now() + interval '1 hour' where type='controller.feed'"; sleep 5; echo "published before any claim: $(q "select count(*) from events where type='controller.feed' and published_at is not null") of 8"
for k in 1 2 3 4 5 6 7 8; do envoy -X POST "$ENVOY_URL/v1/interests/subscribe" -d "{\"session_id\":\"ses-wake-$k\",\"topics\":[\"notifications.agent.ses-wake-$k\"],\"dir\":\"/tmp\",\"title\":\"tester\",\"delivery\":{\"consumer\":true,\"epoch\":\"e1\"}}" -o /dev/null
  C=$(envoy -X POST "$ENVOY_URL/v1/roles/set" -d "{\"session_id\":\"ses-wake-$k\",\"role\":\"legion-twk$k-controller\"}" -o /dev/null -w '%{http_code} in %{time_total} s'); T0=$(q "select extract(epoch from clock_timestamp())*1000")
  for _ in $(seq 1 200); do [ "$(q "select published_at is not null from events where id=${ID[$k]}")" = t ] && break; sleep 0.1; done
  echo "claim $k: $C; marked published $(q "select round((extract(epoch from published_at)*1000 - $T0)::numeric) from events where id=${ID[$k]}") ms after the claim's answer; copies $("$TOOL" dump "notifications.agent.ses-wake-$k" | awk -v i=${ID[$k]} '$3==i' | wc -l); load $(cut -d' ' -f1 /proc/loadavg)"; done
probes; log done
