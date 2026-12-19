#!/usr/bin/env bash
# intake.sh <rates.json>: Dispatch's batch CI-lane intake under load (W2-E1 Step 3b). The listener
# under test (HEAD_ROOT), with ENVOY_CI_LANE=on, on the rig's three-server nats-server 2.15.4 hub,
# admitted through an auth callout that also admits Dispatch's NATS user under natsgrant.Dispatch
# (cilane-intake callout, start_hub's HUB_CALLOUT); the topology applied as the topology service;
# and envoy-dispatch built from HEAD_ROOT on a database of its own on the pod's PostgreSQL
# (DISPATCH_TEST_DATABASE_URL's server). The rates file's phases run one after another as load.sh
# runs them; W2-E1's listener does not publish check_suite, so each check_suite class whose lane is
# false is also published on the lane (cilane-intake publish) at its rate. Every 5 s cilane-intake
# sample reads Dispatch's CI intake metrics, dispatch-ci and the database. After the last phase the
# script waits for dispatch-ci to drain, reports each phase's apply rate and batch p50 and p99 and
# the lag every minute (cilane-intake report), audits every message of ENVOY_CI_EVENTS against
# Dispatch's claims, parked rows and check runs (cilane-intake audit), then runs the audit's
# control: four faults written into the rows, which the audit must name.
#
# BACKLOG=<n> seeds the stream with n workflow_run envelopes (the w1b-load set's bodies) before
# Dispatch's first bind, runs the first phase for BACKLOG_LIVE (70m unless set) and starts Dispatch
# 60 s into it; everything on the stream before Dispatch starts is the backlog. It judges the time
# from the first delivery to the backlog's last acknowledgement, and the live lag meanwhile.
# ONLY_PHASES=<name,...> runs those phases alone and DURATION=<d> runs each for d (a smoke).
#
# CPUs are pinned: the listener alone on one, each NATS server on five, the rig on six and Dispatch
# on four, so the Job needs 26 CPUs at least; PostgreSQL is the pod's sidecar (--postgres-cpus).
# Each verdict is a "CHECK <name>: PASS|FAIL|UNKNOWN" line; it exits with the count of failed checks.
source "$(dirname "$0")/common.sh"
[ $# = 1 ] && [ -f "$1" ] || {
  echo "usage: [BACKLOG=n] [ONLY_PHASES=a,b] [DURATION=d] intake.sh <rates.json>" >&2
  exit 64
}
RATES=$(realpath "$1")
MIN_CPUS=26
BACKLOG=${BACKLOG:-0}
BACKLOG_LIVE=${BACKLOG_LIVE:-70m}
DRAIN_MAX=${DRAIN_MAX:-1800}
LANE_PUBLISH_EVENTS=${LANE_PUBLISH_EVENTS:-check_suite}
DATABASE='postgres://postgres:ci@127.0.0.1:5432/cilane_intake?sslmode=disable'
DISPATCH_PORT=19031
DURL=http://127.0.0.1:$DISPATCH_PORT
PHASES_FILE=$OUT/intake-phases.txt
: "${DISPATCH_TEST_DATABASE_URL:?legion-remote-test.sh names the PostgreSQL sidecar in DISPATCH_TEST_DATABASE_URL}"
r() { jq -r "$@" "$RATES"; }
psqlc() { PGPASSWORD=ci psql -h 127.0.0.1 -U postgres -v ON_ERROR_STOP=1 -X "$@"; }
stamp() { echo "$* $(date +%s%3N)" >> "$PHASES_FILE"; }

log "==== SETUP: rates $(r .name) backlog=$BACKLOG only_phases=${ONLY_PHASES:-all} duration=${DURATION:-as written}"
grep Cpus_allowed_list /proc/self/status
echo "cpu.max $(cat /sys/fs/cgroup/cpu.max 2> /dev/null) memory.max $(cat /sys/fs/cgroup/memory.max 2> /dev/null)"
awk '/model name/ {print; exit}' /proc/cpuinfo
df -h "$DATA"
mapfile -t CPUS < <(awk '/Cpus_allowed_list/ {print $2}' /proc/self/status | tr ',' '\n' | awk -F- '{ if (NF == 2) { for (i = $1; i <= $2; i++) print i } else print $1 }')
log "cpus ${#CPUS[@]}"
((${#CPUS[@]} >= MIN_CPUS)) || {
  log "fewer than $MIN_CPUS CPUs"
  exit 70
}
join() {
  local IFS=,
  echo "$*"
}
LCPU=${CPUS[0]}
NCPU=("$(join "${CPUS[@]:1:5}")" "$(join "${CPUS[@]:6:5}")" "$(join "${CPUS[@]:11:5}")")
RCPU=$(join "${CPUS[@]:16:6}")
DCPU=$(join "${CPUS[@]:22:4}")
log "listener cpu $LCPU; nats ${NCPU[*]}; rig $RCPU; dispatch $DCPU"
fetch_tools || exit 70
WITH_INFRA=1 build_all || exit 70
(cd "$HEAD_ROOT/packages/envoy" && go build -o "$BIN/envoy-dispatch" ./cmd/dispatch) || exit 70
(cd "$ENVOY" && go build -o "$BIN/intake" ./loadtest/cmd/cilane-intake) || exit 70
sha256sum "$BIN/envoy-dispatch" "$BIN/intake" | tee -a "$OUT/binaries.sha256"
"$BIN/hub" schema -schema "$HERE/rates.schema.json" -file "$RATES" || exit 64
# The replay: webhook-replay before #10669 moved it into cilanehub, cilanehub replay after.
if [ -x "$BIN/replay" ]; then REPLAY=("$BIN/replay"); else REPLAY=("$BIN/hub" replay); fi

if r -e '.corpus' > /dev/null; then
  (cd "$ENVOY" && "$BIN/corpus" -mix "$ENVOY/$(r .corpus.mix)" -seed "$(r '.corpus.seed // 1')" -out "$DATA/corpus") > "$OUT/corpus.log" 2>&1 || {
    tail -20 "$OUT/corpus.log"
    exit 70
  }
  tail -2 "$OUT/corpus.log"
fi
BODY_DIRS=$FIX
while read -r set; do
  name=$(basename "$set" .json)
  "$BIN/hub" bodies -fixtures "$FIX" -set "$ENVOY/$set" -out "$DATA/sets/$name" | tee "$OUT/bodies-$name.txt" || exit 70
  BODY_DIRS+=",$DATA/sets/$name"
done < <(r '[.phases[].classes[]?.set // empty] | unique | .[]')

# The phases to run, by index: every phase, those ONLY_PHASES names, or with BACKLOG the first.
PHASES=()
for p in $(seq 0 $(($(r '.phases | length') - 1))); do
  name=$(r --argjson p "$p" '.phases[$p].name')
  if [ "$BACKLOG" != 0 ]; then
    [ "$p" = 0 ] && PHASES+=("$p")
  elif [ -z "${ONLY_PHASES:-}" ] || [[ ",$ONLY_PHASES," == *",$name,"* ]]; then
    PHASES+=("$p")
  fi
done
[ ${#PHASES[@]} -gt 0 ] || {
  log "no phase of $(r .name) is named in ONLY_PHASES=$ONLY_PHASES"
  exit 64
}
duration_of() {
  if [ "$BACKLOG" != 0 ]; then echo "$BACKLOG_LIVE"; elif [ -n "${DURATION:-}" ]; then echo "$DURATION"; else r --argjson p "$1" '.phases[$p].duration'; fi
}

# class_flag PHASE CLASS: the -class flag of class CLASS of phase PHASE (load.sh's).
class_flag() {
  r --arg envoy "$ENVOY" --arg sets "$DATA/sets" --argjson p "$1" --argjson c "$2" '.phases[$p].classes[$c] |
    "name=\(.name),event=\(.event),dir=\(if .set then $sets + "/" + (.set | split("/") | last | rtrimstr(".json")) else $envoy + "/" + .dir end),glob=\(.glob),rate=\(.rate)"
    + (if .weights then ",weights=" + (.weights | to_entries | map("\(.key)=\(.value)") | join(":")) else "" end)
    + (if (.redeliver_every // 0) > 0 then ",redeliver-every=\(.redeliver_every)" else "" end)'
}
# gate PHASE NAME RESULT DETAIL: a CHECK line, or an INFO line where the phase's report_only names NAME.
gate() {
  local phase=$1 name=$2
  if r -e --argjson p "$phase" --arg n "$name" '(.phases[$p].report_only // []) | index($n) != null' > /dev/null; then
    note "$(r --argjson p "$phase" '.phases[$p].name')-$name" "${@:3}"
  else
    check "$(r --argjson p "$phase" '.phases[$p].name')-$name" "${@:3}"
  fi
}
consumer() { natsc consumer info ENVOY_CI_EVENTS dispatch-ci --json 2> /dev/null; }
lastseq() { "$BIN/hub" lastseq -dir "$H/cfg" -stream ENVOY_CI_EVENTS | cut -d' ' -f1; }

log "==== POSTGRES"
for _ in $(seq 1 120); do pg_isready -q -h 127.0.0.1 -p 5432 -U postgres && break; sleep 1; done
psqlc -d postgres -c 'drop database if exists cilane_intake' -c 'create database cilane_intake' || exit 72
psqlc -d cilane_intake -c 'create extension if not exists pg_stat_statements' || exit 72
psqlc -d cilane_intake -Atc "select version()" -c "select name || '=' || current_setting(name) from pg_settings where name in
  ('max_connections', 'shared_buffers', 'effective_cache_size', 'work_mem', 'maintenance_work_mem', 'max_wal_size', 'checkpoint_timeout',
   'synchronous_commit', 'fsync', 'full_page_writes', 'wal_compression', 'shared_preload_libraries', 'max_worker_processes') order by 1" | tee "$OUT/pg-settings.txt"

log "==== HUB, LISTENER, TOPOLOGY"
HUB_CALLOUT="$BIN/intake" start_hub load "${NCPU[@]}" || exit 72
[ -s "$H/cfg/dispatch-token" ] || {
  log "the callout wrote no dispatch-token"
  exit 72
}
# shellcheck disable=SC2086 # LISTENER_ENV is a list of ENV=VALUE words
start_listener "$BIN/listener-head" load ENVOY_CI_LANE=on ${LISTENER_ENV:-} || exit 72
grep 'github ci lane' "$DATA/load-listener.log" | cut -c1-400
topo "$BIN/envoy-infra-head" apply > "$OUT/topology-apply.log" 2>&1 || {
  log "envoy-infra topology apply failed"
  tail -30 "$OUT/topology-apply.log"
  exit 72
}
tail -3 "$OUT/topology-apply.log"
"$BIN/hub" streams -dir "$H/cfg" | cut -c1-300 | tee "$OUT/streams-start.txt"
consumer | jq -c '.config' | tee "$OUT/dispatch-ci-start.json"

if [ "$BACKLOG" != 0 ]; then
  log "==== BACKLOG: $BACKLOG workflow_run envelopes before Dispatch's first bind"
  stamp "backlog start"
  "$BIN/intake" publish -dir "$H/cfg" -kind workflow_run -bodies "$DATA/sets/w1b-load" -glob 'workflow_run-*.json' -count "$BACKLOG" \
    -sent "$DATA/backlog-sent.jsonl" -out "$OUT/backlog-publish.json" | tee "$OUT/backlog-publish.txt" || exit 72
  stamp "backlog seeded"
  "$BIN/hub" streams -dir "$H/cfg" | cut -c1-300 | tee "$OUT/streams-backlog.txt"
fi

DPID=""
SAMPLER=""
LIVE_FROM=0
# start_dispatch: envoy-dispatch pinned to DCPU, admitted as Dispatch's NATS user, on its own
# database, serving on DURL, and the sampler of its intake; waits for /healthz and for its first
# pull on dispatch-ci. Everything on the stream before it starts is LIVE_FROM's backlog.
start_dispatch() {
  LIVE_FROM=$(($(lastseq) + 1))
  # An empty home of its own: the server keeps its signing key under it, and reads no envoy.json.
  local home=$DATA/dispatch-home
  mkdir -p "$DATA/dispatch-web" "$DATA/dispatch-tmp" "$home/.config" "$home/.cache" "$home/.local/share"
  stamp "dispatch start"
  # shellcheck disable=SC2086 # DISPATCH_ENV is a list of ENV=VALUE words
  env -i PATH="$PATH" HOME="$home" XDG_CACHE_HOME="$home/.cache" XDG_CONFIG_HOME="$home/.config" XDG_DATA_HOME="$home/.local/share" \
    TMPDIR="$DATA/dispatch-tmp" GOMAXPROCS=4 DATABASE_URL="$DATABASE" \
    DISPATCH_AGENT_TOKEN="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$DISPATCH_PORT" DISPATCH_SERVER_URL="$DURL" DISPATCH_WEB_DIST="$DATA/dispatch-web" \
    ENVOY_URL=http://127.0.0.1:19020 NATS_URLS="$SERVERS" NATS_SERVICE_TOKEN_FILE="$H/cfg/dispatch-token" ${DISPATCH_ENV:-} \
    taskset -c "$DCPU" "$BIN/envoy-dispatch" > "$DATA/dispatch.log" 2>&1 &
  DPID=$!
  # env and taskset each exec the next, so DPID is envoy-dispatch's own process.
  taskset -c "$RCPU" "$BIN/intake" sample -dir "$H/cfg" -metrics "$DURL/metrics" -database "$DATABASE" -out "$OUT/intake-samples.jsonl" \
    -every 5s -live-from-seq "$LIVE_FROM" -pid "$DPID" > "$OUT/intake-sample.log" 2>&1 &
  SAMPLER=$!
  for _ in $(seq 1 600); do
    curl -fsS --max-time 2 "$DURL/healthz" > /dev/null 2>&1 && break
    kill -0 "$DPID" 2> /dev/null || break
    sleep 1
  done
  if ! curl -fsS --max-time 2 "$DURL/healthz" > /dev/null 2>&1; then
    log "envoy-dispatch did not answer /healthz"
    tail -60 "$DATA/dispatch.log" | cut -c1-600
    return 1
  fi
  stamp "dispatch healthy"
  for _ in $(seq 1 300); do
    consumer | jq -e '.num_waiting > 0 or .delivered.stream_seq > 0' > /dev/null && break
    sleep 1
  done
  if ! consumer | jq -e '.num_waiting > 0 or .delivered.stream_seq > 0' > /dev/null; then
    log "Dispatch made no pull on dispatch-ci in 300 s"
    consumer | jq -c '{num_waiting, num_pending, delivered, ack_floor}'
    grep -i 'ci intake\|dispatch-ci\|ENVOY_CI_EVENTS' "$DATA/dispatch.log" | tail -30 | cut -c1-600
    # ALLOW_NO_PULL=1 goes on, for a run of the rig on a build with no intake: every check that
    # reads the intake then fails, as it must.
    [ "${ALLOW_NO_PULL:-}" = 1 ] || return 1
  else
    stamp "dispatch bound"
  fi
  grep -i 'ci intake' "$DATA/dispatch.log" | head -10 | cut -c1-600
  log "envoy-dispatch up: pid $DPID, live from seq $LIVE_FROM"
}

# start_phase PHASE DURATION: each lane publish of the phase in the background (LANE_PIDS) and the
# replay in the background (REPLAY_PID; 0 with no send).
LANE_PIDS=()
LANE_EVENTS=()
REPLAY_PID=0
start_phase() {
  local p=$1 dur=$2 phase
  phase=$(r --argjson p "$p" '.phases[$p].name')
  read -r CI0 CB0 NO0 <<< "$(seqs)"
  log "==== phase $phase ($dur): CI stream at seq $CI0 ($CB0 B), notifications at seq $NO0"
  stamp "phase start $phase"
  LANE_PIDS=()
  LANE_EVENTS=()
  for c in $(seq 0 $(($(r --argjson p "$p" '(.phases[$p].classes // []) | length') - 1))); do
    local event
    event=$(r --argjson p "$p" --argjson c "$c" '.phases[$p].classes[$c] | select(.lane == false) | .event')
    [ -n "$event" ] && [[ ",$LANE_PUBLISH_EVENTS," == *",$event,"* ]] || continue
    taskset -c "$RCPU" "$BIN/intake" publish -dir "$H/cfg" -kind "$event" \
      -bodies "$(r --arg envoy "$ENVOY" --arg sets "$DATA/sets" --argjson p "$p" --argjson c "$c" '.phases[$p].classes[$c] | if .set then $sets + "/" + (.set | split("/") | last | rtrimstr(".json")) else $envoy + "/" + .dir end')" \
      -glob "$(r --argjson p "$p" --argjson c "$c" '.phases[$p].classes[$c].glob')" \
      -weights "$(r --argjson p "$p" --argjson c "$c" '.phases[$p].classes[$c] | (.weights // {}) | to_entries | map("\(.key)=\(.value)") | join(":")')" \
      -rate "$(r --argjson p "$p" --argjson c "$c" '.phases[$p].classes[$c].rate')" -duration "$dur" \
      -sent "$DATA/$phase-lane-$event.jsonl" -out "$OUT/$phase-lane-$event.json" > "$OUT/$phase-lane-$event.txt" 2>&1 &
    LANE_PIDS+=("$!")
    LANE_EVENTS+=("$event")
  done
  ARGS=()
  local corpus_rate
  corpus_rate=$(r --argjson p "$p" '.phases[$p].corpus_rate // 0')
  if [ "$corpus_rate" != 0 ]; then
    ARGS+=(-corpus "$DATA/corpus" -corpus-rate "$corpus_rate")
  fi
  for c in $(seq 0 $(($(r --argjson p "$p" '(.phases[$p].classes // []) | length') - 1))); do
    ARGS+=(-class "$(class_flag "$p" "$c")")
  done
  if [ ${#ARGS[@]} -gt 0 ] && [ "$(r '.heads_every // 0')" != 0 ]; then
    ARGS+=(-heads-every "$(r '.heads_every')")
  fi
  REPLAY_PID=0
  if [ ${#ARGS[@]} -gt 0 ]; then
    log "replay $phase: ${ARGS[*]} -duration $dur"
    taskset -c "$RCPU" "${REPLAY[@]}" -url "$URL" -secret-file "$DATA/secret" -duration "$dur" -concurrency "$(r '.concurrency // 512')" \
      -sent "$DATA/$phase-sent.jsonl" "${ARGS[@]}" > "$OUT/$phase-replay.txt" 2>&1 &
    REPLAY_PID=$!
  else
    : > "$DATA/$phase-sent.jsonl"
  fi
}

# end_phase PHASE: waits for the phase's sends, then judges what the listener and the lane publishes
# stored (cilanehub verify, load.sh's checks).
end_phase() {
  local p=$1 phase rc=0 sent
  phase=$(r --argjson p "$p" '.phases[$p].name')
  if [ "$REPLAY_PID" != 0 ]; then
    wait "$REPLAY_PID"
    rc=$?
    log "replay $phase exit $rc"
    tail -20 "$OUT/$phase-replay.txt"
    "$BIN/hub" stats -sent "$DATA/$phase-sent.jsonl" > "$OUT/$phase-stats.txt" 2>&1
    grep -E 'answers|^status:' "$OUT/$phase-stats.txt"
    gzip -c "$DATA/$phase-sent.jsonl" > "$OUT/$phase-sent.jsonl.gz"
  fi
  sent=$DATA/$phase-sent.jsonl
  for i in "${!LANE_PIDS[@]}"; do
    wait "${LANE_PIDS[$i]}"
    local lrc=$?
    gate "$p" "lane-${LANE_EVENTS[$i]}" "$lrc" "$(tr '\n' ' ' < "$OUT/$phase-lane-${LANE_EVENTS[$i]}.txt")"
    sent+=",$DATA/$phase-lane-${LANE_EVENTS[$i]}.jsonl"
  done
  stamp "phase end $phase"
  sleep 5
  mapfile -t KINDS < <(r --argjson p "$p" '[(.phases[$p].classes // [])[] | select(.lane != false) | .event] | unique | .[]')
  "$BIN/hub" verify -dir "$H/cfg" -sent "$sent" -bodies "$BODY_DIRS" -from-seq "$((CI0 + 1))" -start-bytes "$CB0" \
    -notif-from-seq "$((NO0 + 1))" -kinds "$(IFS=,; echo "${KINDS[*]}")" -out "$OUT/$phase-verify.json" | tee "$OUT/$phase-verify.txt"
  # The rig's verify writes its stream counts under .counts (#10669 before its replay moved into
  # cilanehub) or .stream, and each kind's verdict under .verdicts or .kinds.
  jq -c '(.stream // .counts) as $s | {stream_msgs: (.stream_msgs // $s.msgs), phase_bytes: (.phase_bytes // $s.phase_bytes), by_kind: (.by_kind // (.kinds | map_values({msgs, flood_msgs, verdict})))}' "$OUT/$phase-verify.json"
  for kind in "${KINDS[@]}"; do
    gate "$p" "$kind-stored-once" "$(jq -r --arg k "$kind" '.kinds[$k].verdict // .verdicts[$k] // "UNKNOWN"' "$OUT/$phase-verify.json")" "$(grep "^verify: $kind: " "$OUT/$phase-verify.txt")"
  done
  if [ "$REPLAY_PID" != 0 ]; then
    gate "$p" no-5xx "$(! grep -qE '^status: .* (5[0-9][0-9]|error) ' "$OUT/$phase-stats.txt" && grep -q '^status: ' "$OUT/$phase-stats.txt"; echo $?)" "$(grep -E '^status:' "$OUT/$phase-stats.txt" | tr '\n' ';')"
    gate "$p" schedule "$rc" "the replay issued every scheduled send of each class and every answer was 2xx (exit $rc)"
  fi
  gate "$p" no-stray-or-double "$(jq -e '(.stream // .counts) | .stored_id_not_sent == 0 and .ids_stored_more_than_once == 0' "$OUT/$phase-verify.json" > /dev/null; echo $?)" "$(jq -c '(.stream // .counts) | {stored_id_not_sent, stored_id_not_a_delivery, ids_stored_more_than_once}' "$OUT/$phase-verify.json")"
}

taskset -c "$RCPU" "$BIN/hub" sample -dir "$H/cfg" -out "$OUT/load-samples.jsonl" -listener-pid "$LPID" -nats-pids "$(join "${NPID[@]}")" -every 5s > "$OUT/load-sample.log" 2>&1 &
HUBSAMPLER=$!
if [ "$BACKLOG" != 0 ]; then
  start_phase "${PHASES[0]}" "$(duration_of "${PHASES[0]}")"
  sleep 60
  start_dispatch || exit 72
  end_phase "${PHASES[0]}"
else
  start_dispatch || exit 72
  for p in "${PHASES[@]}"; do
    start_phase "$p" "$(duration_of "$p")"
    end_phase "$p"
  done
fi

log "==== DRAIN: dispatch-ci to its last message (at most $DRAIN_MAX s)"
drained=1
for _ in $(seq 1 $((DRAIN_MAX / 5))); do
  if consumer | jq -e --argjson last "$(lastseq)" '.num_pending == 0 and .num_ack_pending == 0 and .ack_floor.stream_seq >= $last' > /dev/null; then
    drained=0
    break
  fi
  kill -0 "$DPID" 2> /dev/null || break
  sleep 5
done
stamp "drained"
consumer | jq -c '{num_pending, num_ack_pending, num_redelivered, delivered, ack_floor}' | tee "$OUT/dispatch-ci-end.json"
check intake-drained "$drained" "dispatch-ci acknowledged every message of ENVOY_CI_EVENTS (last seq $(lastseq)) within $DRAIN_MAX s of the last phase: $(jq -c . "$OUT/dispatch-ci-end.json")"
sleep 10
kill "$SAMPLER" "$HUBSAMPLER" 2> /dev/null
wait "$SAMPLER" "$HUBSAMPLER" 2> /dev/null

log "==== REPORT"
report_args=(-samples "$OUT/intake-samples.jsonl" -phases "$PHASES_FILE" -out "$OUT/intake-report.json")
has_peak=$(r '[.phases[].name] | index("10x") != null')
if [ "$BACKLOG" != 0 ]; then
  report_args+=(-backlog-last-seq "$((LIVE_FROM - 1))")
elif [ "$has_peak" = true ] && [[ -z "${ONLY_PHASES:-}" || ",$ONLY_PHASES," == *",10x,"* ]]; then
  report_args+=(-peak 10x)
fi
"$BIN/intake" report "${report_args[@]}" | tee "$OUT/intake-report.txt"
if [ "$BACKLOG" != 0 ]; then
  check backlog-parked-within-1h "$(jq -r '.park_verdict // "UNKNOWN"' "$OUT/intake-report.json")" "$(grep '^report: backlog' "$OUT/intake-report.txt")"
  check backlog-live-lag-under-10m "$(jq -r '.live_lag_verdict // "UNKNOWN"' "$OUT/intake-report.json")" "$(grep '^report: backlog' "$OUT/intake-report.txt")"
  # The drain's own figures: the batches from Dispatch's first delivery to the backlog's last
  # acknowledgement, and the live load after it, read from the same samples.
  bind_ms=$(jq -r '.bind_ms // 0' "$OUT/intake-report.json")
  park_ms=$(jq -r '((.park_s // 0) * 1000 | floor)' "$OUT/intake-report.json")
  if [ "$bind_ms" != 0 ] && [ "$park_ms" != 0 ]; then
    printf 'phase start drain %s\nphase end drain %s\nphase start after-drain %s\nphase end after-drain %s\n' \
      "$bind_ms" "$((bind_ms + park_ms))" "$((bind_ms + park_ms))" "$(awk '/^phase end/ {print $4}' "$PHASES_FILE" | tail -1)" > "$OUT/backlog-drain-phases.txt"
    "$BIN/intake" report -samples "$OUT/intake-samples.jsonl" -phases "$OUT/backlog-drain-phases.txt" -out "$OUT/backlog-drain-report.json" |
      grep '^report: phase' | tee "$OUT/backlog-drain-report.txt"
  fi
elif [[ " ${report_args[*]} " == *" -peak 10x "* ]]; then
  check intake-10x-lag-zero-within-10m "$(jq -r '.peak_verdict // "UNKNOWN"' "$OUT/intake-report.json")" "$(grep '^report: after' "$OUT/intake-report.txt")"
fi
for row in $(jq -r '.phases[] | select(.samples_missing | not) | "\(.name):\(.applied_msgs_per_s):\(.batch_p99_s):\(.full_batch_p99_s)"' "$OUT/intake-report.json"); do
  note "intake-${row%%:*}-apply" PASS "applied $(cut -d: -f2 <<< "$row") a second, batch p99 $(cut -d: -f3 <<< "$row") s, full-batch p99 $(cut -d: -f4 <<< "$row") s"
done

log "==== AUDIT"
"$BIN/intake" audit -dir "$H/cfg" -database "$DATABASE" -out "$OUT/intake-audit.json" > "$OUT/intake-audit.txt" 2>&1
grep -v '^audit: fault' "$OUT/intake-audit.txt" | cut -c1-2000
grep '^audit: fault' "$OUT/intake-audit.txt" | head -20 | cut -c1-600
check intake-applied-or-parked-once "$(jq -r '.verdict // "UNKNOWN"' "$OUT/intake-audit.json" 2> /dev/null || echo UNKNOWN)" "$(grep -E '^audit: (PASS|FAIL|UNKNOWN)' "$OUT/intake-audit.txt" | cut -c1-1500)"
# No gap on a stream that lost nothing: its first sequence stays 1, so a ci_event_gaps row or the
# intake's gap ERROR is a false one. And the intake refused nothing. Dispatch's registry exports a
# counter's series only from its first increment (the gap counter of run …-3b04 read absent for
# 318 samples, then 1), so a refused counter with no series reads 0 only where /metrics declares
# the family; with neither the check is UNKNOWN.
gaps=$(psqlc -d cilane_intake -Atc 'select count(*) from ci_event_gaps' 2> /dev/null || echo unread)
gap_lines=$(grep -c 'messages left the stream before Dispatch read them' "$DATA/dispatch.log")
first_seq=$(jq -r '.stream_first_seq // "unread"' "$OUT/intake-audit.json" 2> /dev/null || echo unread)
check intake-no-gap "$([ "$gaps" = 0 ] && [ "$gap_lines" = 0 ] && [ "$first_seq" = 1 ]; echo $?)" \
  "ci_event_gaps rows $gaps, gap ERROR lines $gap_lines, ENVOY_CI_EVENTS first seq $first_seq"
curl -fsS --max-time 10 "$DURL/metrics" > "$OUT/dispatch-metrics-end.txt" 2>&1
refused=$(awk '/^envoy_dispatch_ci_intake_refused_total/ {n += $NF; seen = 1} END {if (seen) print n; else print "absent"}' "$OUT/dispatch-metrics-end.txt")
declared=$(grep -c '^# \(TYPE\|HELP\) envoy_dispatch_ci_intake_refused_total' "$OUT/dispatch-metrics-end.txt")
case $refused:$declared in
  0:* | absent:[1-9]*) refused_verdict=PASS ;;
  absent:0) refused_verdict=UNKNOWN ;;
  *) refused_verdict=FAIL ;;
esac
check intake-refused-zero "$refused_verdict" "envoy_dispatch_ci_intake_refused_total at the end: $refused ($declared HELP/TYPE lines): $(grep '^envoy_dispatch_ci_intake_refused_total' "$OUT/dispatch-metrics-end.txt" | tr '\n' ' ')"

log "==== DATABASE"
psqlc -d cilane_intake -c "select relname, n_live_tup, pg_size_pretty(pg_total_relation_size(relid)) as total from pg_stat_user_tables
  where relname in ('ci_check_runs', 'ci_event_parked', 'ci_event_positions', 'ci_event_gaps', 'ci_event_projections', 'applied_deliveries')
  order by relname" -c "select kind, reason, count(*), pg_size_pretty(sum(length(payload))::bigint) as payload from ci_event_parked group by 1, 2 order by 1, 2" \
  -c "select effect, count(*) from applied_deliveries group by 1 order by 1" | tee "$OUT/pg-tables.txt"
psqlc -d cilane_intake -c "select round(total_exec_time::numeric, 0) as total_ms, calls, round(mean_exec_time::numeric, 3) as mean_ms,
  rows, left(regexp_replace(query, '\s+', ' ', 'g'), 300) as query from pg_stat_statements order by total_exec_time desc limit 30" > "$OUT/pg-statements.txt" 2>&1
head -40 "$OUT/pg-statements.txt" | cut -c1-400

# The audit's control: four faults written into the rows. The audit must fail and name three
# messages neither applied nor parked and one both, or it cannot see what it checks.
psqlc -d cilane_intake > "$OUT/audit-control-sql.txt" 2>&1 << 'SQL'
begin;
create temp table gone as
  select delivery_id, effect from applied_deliveries where effect = 'ci_check_run' order by delivery_id limit 1;
insert into gone select delivery_id, effect from applied_deliveries where effect = 'ci_job_ack' order by delivery_id limit 1;
delete from applied_deliveries a using gone g where a.delivery_id = g.delivery_id and a.effect = g.effect;
delete from ci_event_parked where (stream_epoch, stream_seq) in
  (select stream_epoch, stream_seq from ci_event_parked order by stream_epoch, stream_seq limit 1);
insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, error, payload, published_at)
  select stream_epoch, stream_seq, 'check_run', 'audit-control', delivery, 'poison', 'the audit''s control', '{}', now()
  from ci_check_runs where delivery not in (select delivery_id from gone) order by check_run_id limit 1;
select (select count(*) from gone) as claims_deleted;
commit;
SQL
cat "$OUT/audit-control-sql.txt"
"$BIN/intake" audit -dir "$H/cfg" -database "$DATABASE" -out "$OUT/audit-control.json" > "$OUT/audit-control.txt" 2>&1
crc=$?
grep -E '^audit: ' "$OUT/audit-control.txt" | grep -v fault | cut -c1-600
check intake-audit-control "$( [ "$crc" != 0 ] && jq -e '.verdict == "FAIL" and ([.by_kind[].missing] | add) == 3 and ([.by_kind[].applied_and_parked] | add) == 1' "$OUT/audit-control.json" > /dev/null; echo $?)" \
  "the audit run again after the control's four faults: exit $crc, $(jq -c '{verdict, missing: ([.by_kind[].missing] | add), both: ([.by_kind[].applied_and_parked] | add)}' "$OUT/audit-control.json" 2> /dev/null)"

log "==== STOP"
kill "$DPID" 2> /dev/null
for _ in $(seq 1 60); do kill -0 "$DPID" 2> /dev/null || break; sleep 1; done
{
  echo "lines $(wc -l < "$DATA/dispatch.log")"
  echo "ERROR lines $(grep -c '"level":"ERROR"\|level=ERROR' "$DATA/dispatch.log")"
  echo "WARN lines $(grep -c '"level":"WARN"\|level=WARN' "$DATA/dispatch.log")"
  echo "--- ci intake lines (first 40)"
  grep -i 'ci intake' "$DATA/dispatch.log" | head -40 | cut -c1-600
  echo "--- ERROR lines (first 40)"
  grep '"level":"ERROR"\|level=ERROR' "$DATA/dispatch.log" | head -40 | cut -c1-600
} > "$OUT/dispatch-summary.txt" 2>&1
gzip -c "$DATA/dispatch.log" > "$DATA/dispatch.log.gz"
if [ "$(stat -c %s "$DATA/dispatch.log.gz")" -lt 400000000 ]; then cp "$DATA/dispatch.log.gz" "$OUT/"; fi
stop_listener load
"$BIN/hub" streams -dir "$H/cfg" | cut -c1-300 | tee "$OUT/streams-end.txt"
stop_hub
df -h "$DATA"
finish
