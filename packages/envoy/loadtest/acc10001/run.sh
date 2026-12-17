#!/usr/bin/env bash
# acc10001: the load (scenario 2) and switch-off (scenario 3) runs of cybermonklabs/legion#10001's
# acceptance, in one build Job pod. Scratch: staged as a Job input, never committed.
set -uo pipefail
OUT=/work/out
DATA=/work/data
BIN=/work/accbin
SRC=/work/src
ENVOY=$SRC/packages/envoy
mkdir -p "$OUT" "$DATA" "$BIN"
DUR_BASE=${DUR_BASE:-10m}
DUR_1X=${DUR_1X:-60m}
DUR_10X=${DUR_10X:-60m}
DUR_OFF=${DUR_OFF:-3m}
CORPUS_RATE=28.315      # 101,934 GitHub deliveries in 2026-12-10T23Z (relay request_count less non-GitHub lines) / 3600
JOB_RATE_1X=27.0147     # 97,253 workflow_job deliveries an hour / 3600
JOB_RATE_10X=270.147
JOB_WEIGHTS=completed=40901,queued=40415,in_progress=15451,waiting=486
SECRET=acc10001-webhook-secret
MACHINE=acc-webhook
FIX=$ENVOY/scripts/fixtures/github/recorded
URL=http://127.0.0.1:19020/webhook/github
log() { echo "[$(date -u +%FT%TZ)] $*"; }

log "==== SETUP"
tar -xzf "$RT_INPUTS/stage.tar.gz" -C "$SRC" || exit 70
log "revisions head=$(git -C "$SRC" rev-parse HEAD) main-base=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)"
go version
uname -r
awk '/Cpus_allowed_list/' /proc/self/status
echo "cpu.max $(cat /sys/fs/cgroup/cpu.max 2>/dev/null) memory.max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"
awk '/model name/ {print; exit}' /proc/cpuinfo
df -h /work
# The CPUs this container may use, one per line; listener 1, each NATS server 5, the rest the rig's.
mapfile -t CPUS < <(awk '/Cpus_allowed_list/ {print $2}' /proc/self/status | tr ',' '\n' | awk -F- '{ if (NF == 2) { for (i = $1; i <= $2; i++) print i } else print $1 }')
log "cpus ${#CPUS[@]}"
(( ${#CPUS[@]} >= 22 )) || { log "fewer than 22 CPUs"; exit 70; }
join() { local IFS=,; echo "$*"; }
LCPU=${CPUS[0]}
NCPU=("$(join "${CPUS[@]:1:5}")" "$(join "${CPUS[@]:6:5}")" "$(join "${CPUS[@]:11:5}")")
RCPU=$(join "${CPUS[@]:16:6}")
log "listener cpu $LCPU; nats ${NCPU[*]}; rig $RCPU"

curl -fsSL -o /tmp/nats.tgz https://github.com/nats-io/nats-server/releases/download/v2.15.4/nats-server-v2.15.4-linux-amd64.tar.gz || exit 70
# SHA256SUMS of nats-io/nats-server v2.15.4, the release agent-infra main's Pulumi.prod.yaml pins for the hub
echo "f18e89a0646174fef4eae3ba9f6e8bec96f277657f089f1c2e6b51d3f37b9d85  /tmp/nats.tgz" | sha256sum -c - || exit 70
tar -xzf /tmp/nats.tgz -C /tmp || exit 70
NATS=/tmp/nats-server-v2.15.4-linux-amd64/nats-server
"$NATS" --version

cd "$ENVOY" || exit 70
go build -o "$BIN/listener-head" ./cmd/listener || exit 70
(cd "$RT_SECOND_ROOT/packages/envoy" && go build -o "$BIN/listener-main" ./cmd/listener) || exit 70
go build -o "$BIN/hub" ./internal/testnats/cmd/acc10001hub || exit 70
go build -o "$BIN/replay" ./loadtest/cmd/acc10001-replay || exit 70
go build -o "$BIN/corpus" ./loadtest/cmd/webhook-corpus || exit 70
sha256sum "$BIN"/* | tee "$OUT/binaries.sha256"
printf '%s' "$SECRET" > "$DATA/secret"
"$BIN/corpus" -mix "$ENVOY/loadtest/cmd/acc10001-replay/mix-acc10001.json" -seed 1 -out "$DATA/corpus" > "$OUT/corpus.log" 2>&1 || { tail -20 "$OUT/corpus.log"; exit 70; }
tail -2 "$OUT/corpus.log"
awk '!/"large": *true/ && /"route": *"github"/' "$DATA/corpus/deliveries.jsonl" | jq -r '.event + " " + .action' | sort | uniq -c | sort -rn > "$OUT/corpus-mix.txt"
cp "$ENVOY/loadtest/cmd/acc10001-replay/mix-acc10001.json" "$OUT/"
log "corpus: $(awk '{s+=$1} END {print s}' "$OUT/corpus-mix.txt") ordinary deliveries"

H=""
NPID=()
CALLOUT=""
LPID=""
start_hub() {
  H=$DATA/$1
  rm -rf "$H"; mkdir -p "$H/cfg"
  "$BIN/hub" setup -dir "$H/cfg" -data "$H" -n 3 >/dev/null || return 1
  NPID=()
  for i in 0 1 2; do
    GOMEMLIMIT=26214MiB taskset -c "${NCPU[$i]}" "$NATS" -c "$H/cfg/nats-$i.conf" > "$OUT/$1-nats-$i.log" 2>&1 &
    NPID[$i]=$!
  done
  for i in 0 1 2; do
    for _ in $(seq 1 120); do curl -fsS "http://127.0.0.1:$((18222 + i))/healthz" >/dev/null 2>&1 && break; sleep 1; done
    curl -fsS "http://127.0.0.1:$((18222 + i))/healthz" >/dev/null 2>&1 || { log "nats-server $i not healthy"; tail -5 "$OUT/$1-nats-$i.log"; return 1; }
  done
  taskset -c "$RCPU" "$BIN/hub" callout -dir "$H/cfg" -machine "$MACHINE" > "$OUT/$1-callout.log" 2>&1 &
  CALLOUT=$!
  for _ in $(seq 1 120); do grep -q 'callout: ready' "$OUT/$1-callout.log" && break; sleep 1; done
  grep -q 'callout: ready' "$OUT/$1-callout.log" || { log "callout not ready"; return 1; }
  "$BIN/hub" provision -dir "$H/cfg" || return 1
  log "hub $1 up: nats pids ${NPID[*]}, callout $CALLOUT"
}
stop_hub() {
  [ -n "$CALLOUT" ] && kill "$CALLOUT" 2>/dev/null
  for p in "${NPID[@]}"; do kill "$p" 2>/dev/null; done
  for p in "${NPID[@]}" $CALLOUT; do wait "$p" 2>/dev/null; done
  du -sh "$H" 2>/dev/null
  rm -rf "$H"/js-*
}
start_listener() {
  local bin=$1 name=$2; shift 2
  env -i PATH="$PATH" HOME="$HOME" PORT=19020 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID="$MACHINE" \
    NATS_URLS=nats://127.0.0.1:14222,nats://127.0.0.1:14223,nats://127.0.0.1:14224 ENVOY_API_TOKEN=acc10001-api \
    NATS_SERVICE_TOKEN_FILE="$H/cfg/token" ENVOY_ALLOW_REMOTE_NATS=1 ENVOY_WEBHOOKS=github \
    ENVOY_GITHUB_WEBHOOK_SECRET="$SECRET" ENVOY_REVIEWER_APP_ID=1 ENVOY_NATS_REPLICAS=3 ENVOY_STREAM_MAX_BYTES=44023414784 \
    GOMEMLIMIT=2560MiB ENVOY_SENDER_MESSAGES_PER_MINUTE=4 ENVOY_SENDER_MESSAGE_BURST=8 ENVOY_SESSION_MAX_AGE=2h "$@" \
    taskset -c "$LCPU" "$bin" > "$DATA/$name-listener.log" 2>&1 &
  LPID=$!
  for _ in $(seq 1 300); do
    grep -q 'envoy-listener webhooks open' "$DATA/$name-listener.log" && break
    kill -0 "$LPID" 2>/dev/null || break
    sleep 1
  done
  if ! grep -q 'envoy-listener webhooks open' "$DATA/$name-listener.log"; then
    log "listener $name did not open its webhooks"; tail -40 "$DATA/$name-listener.log"; return 1
  fi
  log "listener $name up: pid $LPID"
}
stop_listener() {
  kill "$LPID" 2>/dev/null; wait "$LPID" 2>/dev/null
  local name=$1
  {
    echo "lines $(wc -l < "$DATA/$name-listener.log")"
    echo "error lines $(grep -c '"level":"ERROR"' "$DATA/$name-listener.log")"
    echo "github publish failed/refused lines $(grep -cE 'github publish (failed|refused)' "$DATA/$name-listener.log")"
    echo "ci lane stored lines $(grep -c 'github ci lane stored' "$DATA/$name-listener.log")"
    echo "ci lane duplicate lines $(grep -c 'github ci lane duplicate' "$DATA/$name-listener.log")"
    echo "ci lane marker lines $(grep -c 'github ci lane marker' "$DATA/$name-listener.log")"
    echo "delivery failed lines $(grep -c 'failed delivery=\|deliveryFailed\|github publish failed\|record failed' "$DATA/$name-listener.log")"
    echo "nats disconnect/reconnect lines $(grep -ci 'disconnect\|reconnect' "$DATA/$name-listener.log")"
    echo "--- first 30 ERROR lines"; grep '"level":"ERROR"' "$DATA/$name-listener.log" | head -30 | cut -c1-600
    echo "--- github publish failed/refused (first 20)"; grep -E 'github publish (failed|refused)' "$DATA/$name-listener.log" | head -20 | cut -c1-600
    echo "--- disconnect/reconnect (first 20)"; grep -i 'disconnect\|reconnect' "$DATA/$name-listener.log" | head -20 | cut -c1-600
    echo "--- start lines"; head -80 "$DATA/$name-listener.log" | cut -c1-600
  } > "$OUT/$name-listener-summary.txt" 2>&1
  gzip -c "$DATA/$name-listener.log" > "$DATA/$name-listener.log.gz"
  if [ "$(stat -c %s "$DATA/$name-listener.log.gz")" -lt 400000000 ]; then mv "$DATA/$name-listener.log.gz" "$OUT/"; else echo "listener log gz over 400 MB, kept out of the artifacts" >> "$OUT/$name-listener-summary.txt"; fi
}
replay() { # name corpus-or-empty job-rate-or-empty duration
  local name=$1 corpus=$2 jobs=$3 dur=$4 args=()
  [ -n "$corpus" ] && args+=(-corpus "$DATA/corpus" -corpus-rate "$CORPUS_RATE" -heads-every 112)
  [ -n "$jobs" ] && args+=(-jobs "$FIX" -job-rate "$jobs" -job-weights "$JOB_WEIGHTS" -redeliver-every 100)
  log "replay $name: ${args[*]} -duration $dur"
  taskset -c "$RCPU" "$BIN/replay" -url "$URL" -secret-file "$DATA/secret" -duration "$dur" -concurrency 512 -sent "$DATA/$name-sent.jsonl" "${args[@]}" > "$OUT/$name-replay.txt" 2>&1
  local rc=$?
  log "replay $name exit $rc"; tail -12 "$OUT/$name-replay.txt"
  "$BIN/hub" stats -sent "$DATA/$name-sent.jsonl" > "$OUT/$name-stats.txt" 2>&1
  grep -E '^(all|workflow_job) answers|^status:' "$OUT/$name-stats.txt"
  gzip -c "$DATA/$name-sent.jsonl" > "$OUT/$name-sent.jsonl.gz"
}
metrics() {
  curl -fsS "http://127.0.0.1:19020/metrics" > "$DATA/metrics.txt" 2>/dev/null
  grep -E '^(envoy_webhook_ci_lane_total|envoy_webhook_deliveries_total|envoy_webhook_body_refused_total|process_cpu_seconds_total|process_resident_memory_bytes|go_memstats_heap_inuse_bytes|go_goroutines)' "$DATA/metrics.txt" > "$OUT/$1-metrics.txt"
}

log "==== SCENARIO 3: the switch off (main ed0d01bf against head with ENVOY_CI_LANE unset)"
for side in main head; do
  start_hub "s3$side" || exit 71
  taskset -c "$RCPU" "$BIN/hub" apiwatch -dir "$H/cfg" -out "$OUT/s3$side-apiwatch.tsv" > "$OUT/s3$side-apiwatch.log" 2>&1 &
  WATCH=$!
  sleep 2
  start_listener "$BIN/listener-$side" "s3$side" || exit 71
  "$BIN/hub" post -url "$URL" -secret "$SECRET" -fixtures "$FIX" -out "$OUT/s3$side-answers.jsonl"
  sleep 5
  "$BIN/hub" dumpnotif -dir "$H/cfg" -out "$OUT/s3$side-notif.jsonl"
  replay "s3$side-load" corpus "$JOB_RATE_1X" "$DUR_OFF"
  metrics "s3$side"
  "$BIN/hub" streams -dir "$H/cfg" > "$OUT/s3$side-streams.txt" 2>&1
  stop_listener "s3$side"
  kill "$WATCH"; wait "$WATCH" 2>/dev/null
  stop_hub
done
log "s3 answers equal: $(cmp -s <(jq -c '{name,event,delivery,status,body}' "$OUT/s3main-answers.jsonl") <(jq -c '{name,event,delivery,status,body}' "$OUT/s3head-answers.jsonl") && echo yes || echo NO)"
diff <(jq -c '{name,event,delivery,status,body}' "$OUT/s3main-answers.jsonl") <(jq -c '{name,event,delivery,status,body}' "$OUT/s3head-answers.jsonl") | head -20
# GitHub's lane is compared message for message (time fields left out); every other message, such
# as the listener's own listener_ready wake, whose time and random id differ by start, by subject.
for side in main head; do
  jq -c 'select(.subject | startswith("notifications.github."))' "$OUT/s3$side-notif.jsonl" > "$OUT/s3$side-notif-github.jsonl"
  jq -r 'select(.subject | startswith("notifications.github.") | not) | .subject' "$OUT/s3$side-notif.jsonl" > "$OUT/s3$side-notif-other-subjects.txt"
done
log "s3 GitHub-lane messages equal: $(cmp -s "$OUT/s3main-notif-github.jsonl" "$OUT/s3head-notif-github.jsonl" && echo yes || echo NO) ($(wc -l < "$OUT/s3main-notif-github.jsonl") and $(wc -l < "$OUT/s3head-notif-github.jsonl") messages); other subjects equal: $(cmp -s "$OUT/s3main-notif-other-subjects.txt" "$OUT/s3head-notif-other-subjects.txt" && echo yes || echo NO) ($(wc -l < "$OUT/s3main-notif-other-subjects.txt") and $(wc -l < "$OUT/s3head-notif-other-subjects.txt"))"
diff "$OUT/s3main-notif-github.jsonl" "$OUT/s3head-notif-github.jsonl" | head -10 | cut -c1-400
diff "$OUT/s3main-notif-other-subjects.txt" "$OUT/s3head-notif-other-subjects.txt" | head -10
for side in main head; do
  log "s3$side apiwatch: lines $(wc -l < "$OUT/s3$side-apiwatch.tsv"), naming ENVOY_CI_EVENTS $(grep -c 'ENVOY_CI_EVENTS' "$OUT/s3$side-apiwatch.tsv"), on notifications.ci. $(grep -c 'notifications\.ci\.' "$OUT/s3$side-apiwatch.tsv")"
  awk -F'\t' '{print $2}' "$OUT/s3$side-apiwatch.tsv" | sed -E 's/\.[A-Za-z0-9_-]{20,}$/.<id>/' | sort | uniq -c | sort -rn | head -15
  grep -E '^stream ' "$OUT/s3$side-streams.txt" | cut -c1-200
  grep -E '^status:' "$OUT/s3$side-load-stats.txt"
done

# ONLY_S3=1 ends the run here, for a head whose publish path did not change since the last load.
if [ "${ONLY_S3:-}" = 1 ]; then log "==== DONE (scenario 3 only)"; exit 0; fi
log "==== SCENARIO 2: load, ENVOY_CI_LANE=on"
start_hub s2 || exit 72
taskset -c "$RCPU" "$BIN/hub" apiwatch -dir "$H/cfg" -out "$DATA/s2-apiwatch.tsv" > "$OUT/s2-apiwatch.log" 2>&1 &
WATCH=$!
sleep 2
start_listener "$BIN/listener-head" s2 ENVOY_CI_LANE=on || exit 72
"$BIN/hub" streams -dir "$H/cfg" > "$OUT/s2-streams-start.txt" 2>&1
cat "$OUT/s2-streams-start.txt" | cut -c1-300
log "s2 control: the watch saw $(grep -c 'STREAM.INFO.ENVOY_CI_EVENTS' "$DATA/s2-apiwatch.tsv") STREAM.INFO and $(grep -c 'STREAM.CREATE.ENVOY_CI_EVENTS' "$DATA/s2-apiwatch.tsv") STREAM.CREATE of ENVOY_CI_EVENTS at the lane-on start"
taskset -c "$RCPU" "$BIN/hub" sample -dir "$H/cfg" -out "$OUT/s2-samples.jsonl" -listener-pid "$LPID" -nats-pids "$(join "${NPID[@]}")" -every 5s > "$OUT/s2-sample.log" 2>&1 &
SAMPLER=$!
echo "phase start base $(date +%s%3N)" >> "$OUT/s2-phases.txt"
replay s2-base corpus "" "$DUR_BASE"
metrics s2-base
echo "phase end base $(date +%s%3N)" >> "$OUT/s2-phases.txt"
echo "phase start 1x $(date +%s%3N)" >> "$OUT/s2-phases.txt"
replay s2-1x corpus "$JOB_RATE_1X" "$DUR_1X"
echo "phase end 1x $(date +%s%3N)" >> "$OUT/s2-phases.txt"
metrics s2-1x
"$BIN/hub" verify -dir "$H/cfg" -sent "$DATA/s2-1x-sent.jsonl" -fixtures "$FIX" -from-seq 1 -out "$OUT/s2-1x-verify.json"
LAST1=$(jq '.stream_last_seq' "$OUT/s2-1x-verify.json")
echo "phase start 10x $(date +%s%3N)" >> "$OUT/s2-phases.txt"
replay s2-10x corpus "$JOB_RATE_10X" "$DUR_10X"
echo "phase end 10x $(date +%s%3N)" >> "$OUT/s2-phases.txt"
metrics s2-10x
"$BIN/hub" verify -dir "$H/cfg" -sent "$DATA/s2-10x-sent.jsonl" -fixtures "$FIX" -from-seq "$((LAST1 + 1))" -out "$OUT/s2-10x-verify.json"
"$BIN/hub" streams -dir "$H/cfg" > "$OUT/s2-streams-end.txt" 2>&1
cut -c1-300 "$OUT/s2-streams-end.txt"
sleep 10
kill "$SAMPLER"; wait "$SAMPLER" 2>/dev/null
log "==== FAILURE LINE CHECK: the stream refused, one completed delivery sent twice"
"$BIN/hub" delstream -dir "$H/cfg" -name ENVOY_CI_EVENTS | tee "$OUT/s2-failure-line.txt"
sleep 2
G=$(cat /proc/sys/kernel/random/uuid)
N0=$(wc -l < "$DATA/s2-listener.log")
"$BIN/hub" post1 -url "$URL" -secret "$SECRET" -file "$FIX/workflow_job-completed.json" -event workflow_job -delivery "$G" | tee -a "$OUT/s2-failure-line.txt"
sleep 2
N1=$(wc -l < "$DATA/s2-listener.log")
"$BIN/hub" post1 -url "$URL" -secret "$SECRET" -file "$FIX/workflow_job-completed.json" -event workflow_job -delivery "$G" | tee -a "$OUT/s2-failure-line.txt"
sleep 2
{ echo "--- the listener's lines for the first send"; sed -n "$((N0 + 1)),${N1}p" "$DATA/s2-listener.log" | grep -v 'github delivery identity' | cut -c1-500
  echo "--- the listener's lines for the second send"; sed -n "$((N1 + 1)),\$p" "$DATA/s2-listener.log" | grep -v 'github delivery identity' | cut -c1-500; } | tee -a "$OUT/s2-failure-line.txt"
kill "$SAMPLER"; wait "$SAMPLER" 2>/dev/null
stop_listener s2
kill "$WATCH"; wait "$WATCH" 2>/dev/null
awk -F'\t' '{print $2}' "$DATA/s2-apiwatch.tsv" | sed -E 's/^(notifications\.ci\.[^.]+\.[^.]+\.).*/\1*/; s/\.[A-Za-z0-9_-]{20,}$/.<id>/' | sort | uniq -c | sort -rn | head -20 > "$OUT/s2-apiwatch-subjects.txt"
for i in 0 1 2; do tail -5 "$OUT/s2-nats-$i.log" | cut -c1-300; done
stop_hub
log "==== DONE"
exit 0
