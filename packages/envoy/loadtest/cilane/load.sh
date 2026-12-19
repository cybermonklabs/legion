#!/usr/bin/env bash
# load.sh <rates.json>: the CI lane under load (README.md). The listener under test (HEAD_ROOT),
# with ENVOY_CI_LANE=on, on a three-server nats-server 2.15.4 hub admitted through the auth
# callout, takes the phases of the rates file (rates.schema.json) one after another: in each, the
# corpus of other GitHub events at its rate, each class at its rate through cilanehub replay, and
# each flood's bytes published on its lane subject beside them. CPUs are pinned: the listener
# alone on one, each NATS server on five, the rig on six, so the Job needs 22 CPUs at least.
# Each verdict is one "CHECK <phase>-<name>: PASS|FAIL|UNKNOWN" line, a phase's report_only
# names an "INFO" line instead (no-5xx and schedule alone; <kind>-taken and <class>-issued, which
# hold each lane kind to every delivery answered 2xx and each lane class to its whole schedule, are
# gated in every phase). A send due while the rig was stopped goes out late, never dropped: the
# schedule checks hold each class and flood to 99% of its sends within the phase's window and the
# rest within 10 s after it, and an INFO line <phase>-<class>-lateness or
# <phase>-flood-<kind>-lateness reports its largest lateness and its sends later than 100 ms. It
# writes <phase>-verify.json for each phase and summary.json, and exits with the count of failed
# checks.
source "$(dirname "$0")/common.sh"
[ $# = 1 ] && [ -f "$1" ] || {
  echo "usage: load.sh <rates.json>" >&2
  exit 64
}
RATES=$(realpath "$1")
# The CPU lists below take CPUs 0 to 21 of the pod's.
MIN_CPUS=22
r() { jq -r "$@" "$RATES"; }

log "==== SETUP: rates $(r .name)"
# Each phase writes and reads files named after it, so two phases of one name would read each
# other's.
r -e '[.phases[].name] | length == (unique | length)' > /dev/null || {
  log "two phases of $RATES share a name"
  exit 64
}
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
log "listener cpu $LCPU; nats ${NCPU[*]}; rig $RCPU"
fetch_tools || exit 70
build_all || exit 70
"$BIN/hub" schema -schema "$HERE/rates.schema.json" -file "$RATES" || exit 64
if r -e '[.phases[] | select((.corpus_rate // 0) > 0)] | length > 0' > /dev/null && ! r -e '.corpus' > /dev/null; then
  log "a phase names a corpus_rate and the rates file names no corpus"
  exit 64
fi

if r -e '.corpus' > /dev/null; then
  (cd "$ENVOY" && "$BIN/corpus" -mix "$ENVOY/$(r .corpus.mix)" -seed "$(r '.corpus.seed // 1')" -out "$DATA/corpus") > "$OUT/corpus.log" 2>&1 || {
    tail -20 "$OUT/corpus.log"
    exit 70
  }
  tail -2 "$OUT/corpus.log"
  awk '!/"large": *true/ && /"route": *"github"/' "$DATA/corpus/deliveries.jsonl" | jq -r '.event + " " + .action' | sort | uniq -c | sort -rn > "$OUT/corpus-mix.txt"
  cat "$OUT/corpus-mix.txt"
fi
BODY_DIRS=$FIX
while read -r set; do
  name=$(basename "$set" .json)
  "$BIN/hub" bodies -fixtures "$FIX" -set "$ENVOY/$set" -out "$DATA/sets/$name" | tee "$OUT/bodies-$name.txt" || exit 70
  BODY_DIRS+=",$DATA/sets/$name"
done < <(r '[.phases[].classes[]?.set // empty] | unique | .[]')

class_flag() {
  r --arg envoy "$ENVOY" --arg sets "$DATA/sets" --argjson p "$1" --argjson c "$2" '.phases[$p].classes[$c] |
    "name=\(.name),event=\(.event),dir=\(if .set then $sets + "/" + (.set | split("/") | last | rtrimstr(".json")) else $envoy + "/" + .dir end),glob=\(.glob),rate=\(.rate)"
    + (if .weights then ",weights=" + (.weights | to_entries | map("\(.key)=\(.value)") | join(":")) else "" end)
    + (if (.redeliver_every // 0) > 0 then ",redeliver-every=\(.redeliver_every)" else "" end)'
}
gate() {
  local phase=$1 name=$2
  if r -e --argjson p "$phase" --arg n "$name" '(.phases[$p].report_only // []) | index($n) != null' > /dev/null; then
    note "$(r --argjson p "$phase" '.phases[$p].name')-$name" "${@:3}"
  else
    check "$(r --argjson p "$phase" '.phases[$p].name')-$name" "${@:3}"
  fi
}

log "==== LOAD: ENVOY_CI_LANE=on"
start_hub load "${NCPU[@]}" || exit 72
taskset -c "$RCPU" "$BIN/hub" apiwatch -dir "$H/cfg" -out "$DATA/load-apiwatch.tsv" > "$OUT/load-apiwatch.log" 2>&1 &
WATCH=$!
sleep 2
# shellcheck disable=SC2086 # LISTENER_ENV is a list of ENV=VALUE words
start_listener "$BIN/listener-head" load ENVOY_CI_LANE=on ${LISTENER_ENV:-} || exit 72
grep 'github ci lane' "$DATA/load-listener.log" | cut -c1-400
"$BIN/hub" streams -dir "$H/cfg" | cut -c1-300 | tee "$OUT/load-streams-start.txt"
natsc consumer info ENVOY_CI_EVENTS clickhouse-ci --json | jq -c '.config' | tee "$OUT/load-clickhouse-ci-start.json"
log "control: the watch saw $(grep -c 'STREAM.CREATE.ENVOY_CI_EVENTS' "$DATA/load-apiwatch.tsv") STREAM.CREATE of ENVOY_CI_EVENTS and $(grep -c 'CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci' "$DATA/load-apiwatch.tsv") CONSUMER.CREATE of clickhouse-ci at the lane-on start"
taskset -c "$RCPU" "$BIN/hub" sample -dir "$H/cfg" -out "$OUT/load-samples.jsonl" -listener-pid "$LPID" -nats-pids "$(join "${NPID[@]}")" -every 5s > "$OUT/load-sample.log" 2>&1 &
SAMPLER=$!

for p in $(seq 0 $(($(r '.phases | length') - 1))); do
  phase=$(r --argjson p "$p" '.phases[$p].name')
  dur=$(r --argjson p "$p" '.phases[$p].duration')
  read -r ci0 cb0 no0 <<< "$(seqs)"
  log "==== phase $phase ($dur): CI stream at seq $ci0 ($cb0 B), notifications at seq $no0"
  echo "phase start $phase $(date +%s%3N)" >> "$OUT/load-phases.txt"
  FLOODS=()
  FLOOD_KINDS=()
  for f in $(seq 0 $(($(r --argjson p "$p" '(.phases[$p].floods // []) | length') - 1))); do
    subject=$(r --argjson p "$p" --argjson f "$f" '.phases[$p].floods[$f].subject')
    kind=${subject##*.}
    taskset -c "$RCPU" "$BIN/hub" flood -dir "$H/cfg" -subject "$subject" -rate "$(r --argjson p "$p" --argjson f "$f" '.phases[$p].floods[$f].rate')" \
      -size "$(r --argjson p "$p" --argjson f "$f" '.phases[$p].floods[$f].size')" -duration "$dur" -out "$OUT/$phase-flood-$kind.json" > "$OUT/$phase-flood-$kind.txt" 2>&1 &
    FLOODS+=("$!")
    FLOOD_KINDS+=("$kind")
  done
  args=()
  corpus_rate=$(r --argjson p "$p" '.phases[$p].corpus_rate // 0')
  if [ "$corpus_rate" != 0 ]; then
    args+=(-corpus "$DATA/corpus" -corpus-rate "$corpus_rate")
  fi
  for c in $(seq 0 $(($(r --argjson p "$p" '(.phases[$p].classes // []) | length') - 1))); do
    args+=(-class "$(class_flag "$p" "$c")")
  done
  if [ ${#args[@]} -gt 0 ] && [ "$(r '.heads_every // 0')" != 0 ]; then
    args+=(-heads-every "$(r '.heads_every')")
  fi
  rc=0
  if [ ${#args[@]} -gt 0 ]; then
    log "replay $phase: ${args[*]} -duration $dur"
    taskset -c "$RCPU" "$BIN/hub" replay -url "$URL" -secret-file "$DATA/secret" -duration "$dur" -concurrency "$(r '.concurrency // 512')" -sent "$DATA/$phase-sent.jsonl" "${args[@]}" > "$OUT/$phase-replay.txt" 2>&1
    rc=$?
    log "replay $phase exit $rc"
    tail -20 "$OUT/$phase-replay.txt"
    "$BIN/hub" stats -sent "$DATA/$phase-sent.jsonl" > "$OUT/$phase-stats.txt" 2>&1
    grep -E 'answers|^status:' "$OUT/$phase-stats.txt"
    gzip -c "$DATA/$phase-sent.jsonl" > "$OUT/$phase-sent.jsonl.gz"
    for class in $([ "$corpus_rate" = 0 ] || echo corpus) $(r --argjson p "$p" '(.phases[$p].classes // [])[].name'); do
      note_lateness "$phase-$class-lateness" class_lateness "$OUT/$phase-replay.txt" "$class"
    done
  else
    : > "$DATA/$phase-sent.jsonl"
  fi
  for i in "${!FLOODS[@]}"; do
    wait "${FLOODS[$i]}"
    frc=$?
    gate "$p" "flood-${FLOOD_KINDS[$i]}" "$frc" "$(tr '\n' ' ' < "$OUT/$phase-flood-${FLOOD_KINDS[$i]}.txt")"
    note_lateness "$phase-flood-${FLOOD_KINDS[$i]}-lateness" flood_lateness "$OUT/$phase-flood-${FLOOD_KINDS[$i]}.json"
  done
  echo "phase end $phase $(date +%s%3N)" >> "$OUT/load-phases.txt"
  metrics "$phase"
  sleep 5
  # The lane classes' events are judged; a phase with none judges no kind, and verify reports each
  # kind it saw as not judged.
  mapfile -t KINDS < <(r --argjson p "$p" '[(.phases[$p].classes // [])[] | select(.lane != false) | .event] | unique | .[]')
  # A lane class's event is the only kind a delivery may be stored as; a flood's messages may be on
  # its own kind alone. Any other message on the lane, a corpus delivery's among them, fails
  # no-stray-or-double.
  lane=$(r -c --argjson p "$p" '[(.phases[$p].classes // [])[] | select(.lane != false) | .event] | unique')
  floods=$(r -c --argjson p "$p" '[(.phases[$p].floods // [])[] | .subject | split(".") | last] | unique')
  v=$OUT/$phase-verify.json
  "$BIN/hub" verify -dir "$H/cfg" -sent "$DATA/$phase-sent.jsonl" -bodies "$BODY_DIRS" -from-seq "$((ci0 + 1))" -start-bytes "$cb0" \
    -notif-from-seq "$((no0 + 1))" -kinds "$(join "${KINDS[@]}")" -out "$v" | tee "$OUT/$phase-verify.txt"
  jq -c '{stream, kinds: (.kinds | map_values({msgs, flood_msgs, bytes}))}' "$v"
  for kind in "${KINDS[@]}"; do
    gate "$p" "$kind-stored-once" "$(jq -r --arg k "$kind" '.kinds[$k].verdict // "UNKNOWN"' "$v")" "$(grep "^verify: $kind: " "$OUT/$phase-verify.txt")"
    gate "$p" "github-lane-$kind" "$(jq -r --arg k "$kind" '.kinds[$k].github_lane // "UNKNOWN"' "$v")" "$(grep "^verify: $kind github lane: " "$OUT/$phase-verify.txt")"
    gate "$p" "$kind-taken" "$(kind_taken "$v" "$kind"; echo $?)" "$(jq -c --arg k "$kind" '.kinds[$k] | {distinct_ids, answered_2xx, not_2xx}' "$v")"
  done
  if [ ${#args[@]} -gt 0 ]; then
    gate "$p" no-5xx "$(! grep -qE '^status: .* (5[0-9][0-9]|error) ' "$OUT/$phase-stats.txt" && grep -q '^status: ' "$OUT/$phase-stats.txt"; echo $?)" "$(grep -E '^status:' "$OUT/$phase-stats.txt" | tr '\n' ';')"
    gate "$p" schedule "$rc" "the replay issued every scheduled send of each class and every answer was 2xx (exit $rc)"
    # Each lane class issued its whole schedule at its rate: an arrival the replay dropped is load
    # the listener never took. report_only cannot name this check.
    while read -r class; do
      issued=$(class_issued "$OUT/$phase-replay.txt" "$class")
      took=$?
      gate "$p" "$class-issued" "$took" "class $class issued $issued scheduled$(grep "^incomplete: $class " "$OUT/$phase-replay.txt" | sed 's/^/; /')"
    done < <(r --argjson p "$p" '(.phases[$p].classes // [])[] | select(.lane != false) | .name')
  fi
  if [ "$(jq '.stream.read // 0' "$v")" = 0 ]; then
    note "$phase-stream-kept-all" UNKNOWN "the phase put nothing on ENVOY_CI_EVENTS: no message to keep"
  else
    # The lane classes' and the floods' kinds are the only kinds the phase may put on the lane.
    gate "$p" no-stray-or-double "$(stream_clean "$v" "$lane" "$floods"; echo $?)" "$(jq -c --argjson lane "$lane" --argjson floods "$floods" '{stored_id_not_sent: .stream.stored_id_not_sent, stored_id_not_a_delivery: .stream.stored_id_not_a_delivery, ids_stored_more_than_once: .stream.ids_stored_more_than_once, other_kinds: ([.kinds | to_entries[] | select(.value.msgs - .value.flood_msgs > 0) | .key] - $lane), other_flood_kinds: ([.kinds | to_entries[] | select(.value.flood_msgs > 0) | .key] - $floods)}' "$v")"
    gate "$p" stream-kept-all "$(jq -e '.stream.first_seq == 1 and .stream.msgs == .stream.last_seq' "$v" > /dev/null; echo $?)" "ENVOY_CI_EVENTS dropped no message: $(jq -c '.stream | {first_seq, last_seq, msgs, bytes, max_bytes}' "$v")"
  fi
done

"$BIN/hub" streams -dir "$H/cfg" | cut -c1-300 | tee "$OUT/load-streams-end.txt"
natsc consumer info ENVOY_CI_EVENTS clickhouse-ci --json > "$OUT/load-clickhouse-ci-end.json"
natsc stream info ENVOY_CI_EVENTS --json > "$OUT/load-ci-events-end.json"
pend=$(jq '.num_pending' "$OUT/load-clickhouse-ci-end.json")
msgs=$(jq '.state.messages' "$OUT/load-ci-events-end.json")
check clickhouse-ci-pending "$([ "$pend" = "$msgs" ] && [ "$msgs" -gt 0 ]; echo $?)" "clickhouse-ci num_pending $pend, ENVOY_CI_EVENTS messages $msgs"
sleep 10
kill "$SAMPLER"
wait "$SAMPLER" 2> /dev/null
stop_listener load
kill "$WATCH"
wait "$WATCH" 2> /dev/null
awk -F'\t' '{print $2}' "$DATA/load-apiwatch.tsv" | sed -E 's/\.[A-Za-z0-9_-]{20,}$/.<id>/' | sort | uniq -c | sort -rn | head -20 > "$OUT/load-apiwatch-subjects.txt"
cat "$OUT/load-apiwatch-subjects.txt"
for i in 0 1 2; do tail -3 "$OUT/load-nats-$i.log" | cut -c1-300; done
stop_hub
finish
